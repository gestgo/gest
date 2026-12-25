package graphql

import (
	"encoding"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/graphql-go/graphql"
	"github.com/graphql-go/graphql/language/ast"

	"github.com/gestgo/gest/package/core/gest"
)

// int64Scalar travels as a string, since JavaScript cannot hold every value.
var int64Scalar = graphql.NewScalar(graphql.ScalarConfig{
	Name: "Int64", Description: "A 64-bit integer, sent as a string.",
	Serialize: func(v any) any { return fmt.Sprint(v) },
	ParseValue: func(v any) any {
		switch x := v.(type) {
		case string:
			return integer(x)
		case float64:
			return integer(strconv.FormatFloat(x, 'f', -1, 64))
		}
		return nil
	},
	ParseLiteral: func(v ast.Value) any {
		switch x := v.(type) {
		case *ast.IntValue:
			return integer(x.Value)
		case *ast.StringValue:
			return integer(x.Value)
		}
		return nil
	},
})

func integer(s string) any {
	if _, err := strconv.ParseInt(s, 10, 64); err != nil {
		if _, err := strconv.ParseUint(s, 10, 64); err != nil {
			return nil
		}
	}
	return json.Number(s)
}

var jsonScalar = graphql.NewScalar(graphql.ScalarConfig{
	Name: "JSON", Description: "Any JSON value.",
	Serialize:    func(v any) any { return v },
	ParseValue:   func(v any) any { return v },
	ParseLiteral: literal,
})

func literal(v ast.Value) any {
	switch x := v.(type) {
	case *ast.StringValue:
		return x.Value
	case *ast.BooleanValue:
		return x.Value
	case *ast.IntValue:
		return json.Number(x.Value)
	case *ast.FloatValue:
		return json.Number(x.Value)
	case *ast.EnumValue:
		return x.Value
	case *ast.ListValue:
		out := make([]any, len(x.Values))
		for i, e := range x.Values {
			out[i] = literal(e)
		}
		return out
	case *ast.ObjectValue:
		out := map[string]any{}
		for _, f := range x.Fields {
			out[f.Name.Value] = literal(f.Value)
		}
		return out
	}
	return nil
}

var (
	timeType  = reflect.TypeFor[time.Time]()
	emptyType = reflect.TypeFor[gest.Empty]()
	textType  = reflect.TypeFor[encoding.TextMarshaler]()
	jsonType  = reflect.TypeFor[json.Marshaler]()
	validName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$|^_[A-Za-z0-9][A-Za-z0-9_]*$`)
	badChars  = regexp.MustCompile(`[^A-Za-z0-9_]+`)
	packages  = regexp.MustCompile(`[\w.~-]+/`)
)

type builder struct {
	s       *Server
	names   map[string]reflect.Type
	objects map[reflect.Type]*graphql.Object
	inputs  map[reflect.Type]*graphql.InputObject
	extra   map[reflect.Type][]*gest.Route // Field routes by parent
	errs    []error
}

func (s *Server) build(routes []*gest.Route) (graphql.Schema, error) {
	b := &builder{s: s, names: map[string]reflect.Type{}, objects: map[reflect.Type]*graphql.Object{},
		inputs: map[reflect.Type]*graphql.InputObject{}, extra: map[reflect.Type][]*gest.Route{}}
	for _, name := range []string{"Query", "Mutation", "String", "Int", "Float", "Boolean", "ID", "DateTime", "Int64", "JSON"} {
		b.names[name] = nil
	}
	roots := map[string]graphql.Fields{query: {}, mutation: {}}
	for _, r := range routes {
		if f, ok := r.Value(parentTypeKey{}).(fieldOf); ok {
			b.extra[f.parent] = append(b.extra[f.parent], r)
		} else if roots[r.Method()] == nil {
			return graphql.Schema{}, fmt.Errorf("%s: declare it with graphql.Query, Mutation or Field", r.Name())
		}
	}
	for _, r := range routes {
		if fields := roots[r.Method()]; fields != nil {
			b.add(fields, r, r.Pattern())
		}
	}
	for parent, routes := range b.extra {
		if b.objects[parent] == nil {
			b.fail("%s: no query or mutation returns %s", routes[0].Name(), parent)
		}
	}
	if len(roots[query]) == 0 {
		b.fail("graphql: a schema needs at least one graphql.Query")
	}
	if err := errors.Join(b.errs...); err != nil {
		return graphql.Schema{}, err
	}
	cfg := graphql.SchemaConfig{Query: graphql.NewObject(graphql.ObjectConfig{Name: "Query", Fields: roots[query]})}
	if len(roots[mutation]) > 0 {
		cfg.Mutation = graphql.NewObject(graphql.ObjectConfig{Name: "Mutation", Fields: roots[mutation]})
	}
	return graphql.NewSchema(cfg)
}

func (b *builder) fail(format string, args ...any) {
	b.errs = append(b.errs, fmt.Errorf(format, args...))
}

// add turns a route into a field.
func (b *builder) add(to graphql.Fields, r *gest.Route, name string) {
	if !validName.MatchString(name) {
		b.fail("%s: %q is not a GraphQL name", r.Name(), name)
		return
	}
	if to[name] != nil {
		b.fail("%s: the field %q exists twice", r.Name(), name)
		return
	}
	f := &graphql.Field{Name: name, Resolve: b.s.resolver(r)}
	f.Description, _ = r.Value(docKey{}).(string)
	if in := deref(r.In()); in != emptyType {
		if in.Kind() != reflect.Struct || in == timeType {
			b.fail("%s: the input must be a struct whose fields are the arguments, not %s", r.Name(), r.In())
			return
		}
		f.Args = graphql.FieldConfigArgument{}
		for _, x := range fields(in) {
			f.Args[x.name] = &graphql.ArgumentConfig{Type: b.argument(x, r.Name()), Description: x.doc}
		}
	}
	if r.Out() == emptyType {
		f.Type = graphql.NewNonNull(graphql.Boolean)
	} else {
		f.Type = b.output(r.Out(), false, r.Name())
	}
	to[name] = f
}

type structField struct {
	reflect.StructField
	name string
	doc  string
}

func (f structField) id() bool { return f.Tag.Get("graphql") == "ID" }

func fields(t reflect.Type) (out []structField) {
	seen := map[string]bool{}
	for _, sf := range reflect.VisibleFields(t) {
		tag := sf.Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		if tag == "-" || sf.Tag.Get("graphql") == "-" || !sf.IsExported() ||
			sf.Anonymous && name == "" && deref(sf.Type).Kind() == reflect.Struct {
			continue
		}
		if name == "" {
			name = strings.ToLower(sf.Name[:1]) + sf.Name[1:]
			if sf.Name == strings.ToUpper(sf.Name) { // ID, URL
				name = strings.ToLower(sf.Name)
			}
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, structField{sf, name, sf.Tag.Get("doc")})
		}
	}
	return out
}

func deref(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// scalar returns nil for types that are not scalars.
func scalar(t reflect.Type) *graphql.Scalar {
	switch {
	case t == timeType:
		return graphql.DateTime
	case t.Implements(textType) || reflect.PointerTo(t).Implements(textType):
		return graphql.String
	case t.Implements(jsonType) || reflect.PointerTo(t).Implements(jsonType), t.Kind() == reflect.Map, t.Kind() == reflect.Interface:
		return jsonScalar
	case t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8:
		return graphql.String
	}
	switch t.Kind() {
	case reflect.String:
		return graphql.String
	case reflect.Bool:
		return graphql.Boolean
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Uint8, reflect.Uint16:
		return graphql.Int
	case reflect.Int64, reflect.Uint, reflect.Uint32, reflect.Uint64:
		return int64Scalar
	case reflect.Float32, reflect.Float64:
		return graphql.Float
	}
	return nil
}

// name reserves the name of a type.
func (b *builder) name(t reflect.Type, input bool, where string) string {
	if t.Name() == "" {
		b.fail("%s: give the type %s a name", where, t)
		return "Unnamed"
	}
	name := strings.Trim(badChars.ReplaceAllString(packages.ReplaceAllString(t.Name(), ""), "_"), "_")
	if input {
		name = strings.TrimSuffix(strings.TrimSuffix(name, "DTO"), "Input") + "Input"
	}
	name = strings.ToUpper(name[:1]) + name[1:]
	if other, taken := b.names[name]; taken {
		b.fail("%s: the GraphQL type %s would mean both %v and %v; rename one", where, name, other, t)
	}
	b.names[name] = t
	return name
}

func (b *builder) output(t reflect.Type, id bool, where string) graphql.Output {
	nullable := t.Kind() == reflect.Pointer || t.Kind() == reflect.Interface || t.Kind() == reflect.Map
	t = deref(t)
	var out graphql.Output
	switch s := scalar(t); {
	case id:
		out = graphql.ID
	case s != nil:
		out = s
		nullable = nullable || s == jsonScalar
	case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
		out = graphql.NewList(b.output(t.Elem(), false, where))
	case t.Kind() == reflect.Struct:
		out = b.object(t, where)
	default:
		b.fail("%s: GraphQL cannot represent %s", where, t)
		out = graphql.String
	}
	if nullable {
		return out
	}
	return graphql.NewNonNull(out)
}

func (b *builder) object(t reflect.Type, where string) *graphql.Object {
	if o := b.objects[t]; o != nil {
		return o
	}
	fs := graphql.Fields{}
	o := graphql.NewObject(graphql.ObjectConfig{Name: b.name(t, false, where), Fields: graphql.FieldsThunk(func() graphql.Fields { return fs })})
	b.objects[t] = o // before the fields, which may refer to it
	for _, x := range fields(t) {
		at := t.String() + "." + x.Name
		if !validName.MatchString(x.name) {
			b.fail("%s: %q is not a GraphQL name", at, x.name)
			continue
		}
		fs[x.name] = &graphql.Field{Name: x.name, Description: x.doc, Type: b.output(x.Type, x.id(), at), Resolve: read(x.Index)}
	}
	for _, r := range b.extra[t] {
		b.add(fs, r, r.Value(parentTypeKey{}).(fieldOf).name)
	}
	if len(fs) == 0 {
		b.fail("%s: %s has no fields to show", where, t)
	}
	return o
}

func read(index []int) graphql.FieldResolveFn {
	return func(p graphql.ResolveParams) (any, error) {
		v := reflect.ValueOf(p.Source)
		for v.Kind() == reflect.Pointer {
			v = v.Elem()
		}
		f, err := v.FieldByIndexErr(index)
		if err != nil { // inside an embedded nil pointer
			return nil, nil
		}
		return output(f), nil
	}
}

// output prepares a value for the executor.
func output(v reflect.Value) any {
	if !v.IsValid() || v.Kind() == reflect.Pointer && v.IsNil() || v.Kind() == reflect.Interface && v.IsNil() {
		return nil
	}
	x := v.Interface()
	t := deref(v.Type())
	switch s := scalar(t); {
	case t == timeType:
		return x
	case s == graphql.String && t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 && !t.Implements(textType):
		return base64.StdEncoding.EncodeToString(reflect.Indirect(v).Bytes())
	case s == graphql.String:
		if m, ok := x.(encoding.TextMarshaler); ok {
			b, err := m.MarshalText()
			if err != nil {
				return nil
			}
			return string(b)
		}
		for v.Kind() == reflect.Pointer {
			v = v.Elem()
		}
		if v.Kind() == reflect.String { // named string types
			return v.String()
		}
		return x
	case s != nil && s != jsonScalar:
		for v.Kind() == reflect.Pointer {
			v = v.Elem()
		}
		switch { // named number types
		case v.CanInt():
			return v.Int()
		case v.CanUint():
			return v.Uint()
		case v.CanFloat():
			return v.Float()
		}
		return v.Bool()
	case s == nil && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array):
		v = reflect.Indirect(v)
		out := make([]any, v.Len()) // also turns a nil slice into an empty list
		for i := range out {
			out[i] = output(v.Index(i))
		}
		return out
	}
	return x
}

func (b *builder) argument(x structField, where string) graphql.Input {
	if !validName.MatchString(x.name) {
		b.fail("%s: %q is not a GraphQL name", where, x.name)
	}
	t := graphql.Input(graphql.ID)
	if !x.id() {
		t = b.input(x.Type, where+" argument "+x.name)
	}
	for _, rule := range strings.Split(x.Tag.Get("validate"), ",") {
		if rule == "dive" {
			break
		}
		if rule == "required" {
			return graphql.NewNonNull(t)
		}
	}
	return t
}

func (b *builder) input(t reflect.Type, where string) graphql.Input {
	t = deref(t)
	if s := scalar(t); s != nil {
		return s
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		return graphql.NewList(graphql.NewNonNull(b.input(t.Elem(), where)))
	case reflect.Struct:
		if o := b.inputs[t]; o != nil {
			return o
		}
		fs := graphql.InputObjectConfigFieldMap{}
		o := graphql.NewInputObject(graphql.InputObjectConfig{Name: b.name(t, true, where),
			Fields: graphql.InputObjectConfigFieldMapThunk(func() graphql.InputObjectConfigFieldMap { return fs })})
		b.inputs[t] = o
		for _, x := range fields(t) {
			fs[x.name] = &graphql.InputObjectFieldConfig{Type: b.argument(x, t.String()), Description: x.doc}
		}
		if len(fs) == 0 {
			b.fail("%s: %s has no fields", where, t)
		}
		return o
	}
	b.fail("%s: GraphQL cannot represent %s", where, t)
	return graphql.String
}
