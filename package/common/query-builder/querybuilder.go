// Package querybuilder turns filters sent by clients into database queries.
//
//	{"condition": "and", "rules": [
//	  {"field": "age", "operator": ">=", "value": 18},
//	  {"condition": "or", "rules": [...]}
//	]}
//
// Clients can only use fields tagged `filterable:"true"`, by their JSON names.
// Values are converted to the type of the field.
package querybuilder

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
)

// Limits on filters, which come from untrusted clients.
const (
	MaxDepth = 8
	MaxRules = 100
)

// ErrInvalid is wrapped by every error caused by the client's filter.
var ErrInvalid = errors.New("invalid filter")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Operator compares a field with a value.
type Operator string

// Supported operators.
const (
	Eq       Operator = "="
	Ne       Operator = "!="
	Lt       Operator = "<"
	Lte      Operator = "<="
	Gt       Operator = ">"
	Gte      Operator = ">="
	In       Operator = "in"
	NotIn    Operator = "not in"
	Contains Operator = "contains" // case-insensitive substring
)

// Field is a filterable field. Path holds the struct fields that lead to it.
type Field struct {
	Name string
	Path []reflect.StructField
	Type reflect.Type
}

// Node is a checked filter: a group when Children is set, otherwise a
// comparison. In and NotIn have a slice of the field's type as Value.
type Node struct {
	Or       bool
	Children []*Node

	Field    Field
	Operator Operator
	Value    any
}

type rule struct {
	Field     string          `json:"field"`
	Operator  Operator        `json:"operator"`
	Value     json.RawMessage `json:"value"`
	Condition string          `json:"condition"`
	Rules     []rule          `json:"rules"`
}

// Parse checks a filter against the struct T. An empty filter returns nil.
func Parse[T any](filter []byte) (*Node, error) {
	if len(strings.TrimSpace(string(filter))) == 0 {
		return nil, nil
	}
	var r rule
	if err := json.Unmarshal(filter, &r); err != nil {
		return nil, invalid("%v", err)
	}
	p := parser{root: reflect.TypeFor[T]()}
	return p.parse(r, 1)
}

type parser struct {
	root  reflect.Type
	count int
}

func (p *parser) parse(r rule, depth int) (*Node, error) {
	if p.count++; p.count > MaxRules {
		return nil, invalid("more than %d rules", MaxRules)
	}
	if depth > MaxDepth {
		return nil, invalid("nested deeper than %d", MaxDepth)
	}
	if r.Field != "" {
		return p.compare(r)
	}
	n := &Node{}
	switch strings.ToLower(r.Condition) {
	case "and", "":
	case "or":
		n.Or = true
	default:
		return nil, invalid("unknown condition %q", r.Condition)
	}
	for _, c := range r.Rules {
		child, err := p.parse(c, depth+1)
		if err != nil {
			return nil, err
		}
		if child != nil {
			n.Children = append(n.Children, child)
		}
	}
	if len(n.Children) == 0 {
		return nil, nil
	}
	return n, nil
}

func (p *parser) compare(r rule) (*Node, error) {
	f, err := p.field(r.Field)
	if err != nil {
		return nil, err
	}
	n := &Node{Field: f, Operator: r.Operator}
	want := f.Type
	switch r.Operator {
	case Eq, Ne, Lt, Lte, Gt, Gte:
	case In, NotIn:
		want = reflect.SliceOf(f.Type)
	case Contains:
		if f.Type.Kind() != reflect.String {
			return nil, invalid("%q is not text", r.Field)
		}
	default:
		return nil, invalid("unknown operator %q", r.Operator)
	}
	if v := strings.TrimSpace(string(r.Value)); v == "" || v == "null" {
		return nil, invalid("%q has no value", r.Field)
	}
	v := reflect.New(want)
	if err := json.Unmarshal(r.Value, v.Interface()); err != nil {
		return nil, invalid("bad value for %q", r.Field)
	}
	if want != f.Type && v.Elem().Len() == 0 {
		return nil, invalid("%q has an empty list", r.Field)
	}
	n.Value = v.Elem().Interface()
	return n, nil
}

func (p *parser) field(name string) (Field, error) {
	f := Field{Name: name, Type: p.root}
	for _, part := range strings.Split(name, ".") {
		t := f.Type
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
			t = t.Elem()
		}
		sf, ok := lookup(t, part)
		if !ok {
			// The same message for hidden and missing fields, so that clients
			// cannot probe for hidden ones.
			return Field{}, invalid("cannot filter by %q", name)
		}
		f.Path = append(f.Path, sf)
		f.Type = sf.Type
	}
	for f.Type.Kind() == reflect.Pointer || f.Type.Kind() == reflect.Slice && f.Type.Elem().Kind() != reflect.Uint8 {
		f.Type = f.Type.Elem()
	}
	if f.Type.Kind() == reflect.Struct && f.Type != reflect.TypeFor[time.Time]() {
		return Field{}, invalid("cannot filter by %q", name)
	}
	return f, nil
}

func lookup(t reflect.Type, name string) (reflect.StructField, bool) {
	if t.Kind() != reflect.Struct {
		return reflect.StructField{}, false
	}
	for _, sf := range reflect.VisibleFields(t) {
		public, _, _ := strings.Cut(sf.Tag.Get("json"), ",")
		if public == "" {
			public = sf.Name
		}
		if public == name && sf.IsExported() && sf.Tag.Get("filterable") == "true" {
			return sf, true
		}
	}
	return reflect.StructField{}, false
}
