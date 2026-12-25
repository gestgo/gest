package openapi

import (
	"encoding"
	"encoding/json"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gestgo/gest/package/core/gest"
)

var (
	emptyType    = reflect.TypeFor[gest.Empty]()
	timeType     = reflect.TypeFor[time.Time]()
	rawType      = reflect.TypeFor[json.RawMessage]()
	jsonType     = reflect.TypeFor[json.Marshaler]()
	textType     = reflect.TypeFor[encoding.TextMarshaler]()
	notNameChars = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)
	packagePath  = regexp.MustCompile(`[\w.~-]+/`)
)

// component identifies a named schema. Inputs and outputs differ in which
// fields are required.
type component struct {
	t     reflect.Type
	input bool
}

type generator struct {
	schemas object
	names   map[component]string
}

func deref(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// input splits the input type into parameters and a body.
func (g *generator) input(r *gest.Route) (params []object, body object, required bool) {
	t := deref(r.In())
	if t == emptyType {
		return nil, nil, false
	}
	hasBody := r.Method() != http.MethodGet && r.Method() != http.MethodDelete
	if t.Kind() != reflect.Struct || t == timeType {
		if hasBody {
			body = g.schema(t, true)
		}
		return nil, body, hasBody
	}
	var bodyFields []field
	for _, f := range fields(t) {
		in := ""
		for _, source := range [][2]string{{"param", "path"}, {"query", "query"}, {"header", "header"}} {
			name, _, _ := strings.Cut(f.Tag.Get(source[0]), ",")
			if name == "" || name == "-" {
				continue
			}
			in = source[1]
			p := object{"name": name, "in": in, "schema": g.fieldSchema(f, true)}
			if in == "path" || f.required(true) {
				p["required"] = true
			}
			if d := f.Tag.Get("doc"); d != "" {
				p["description"] = d
			}
			params = append(params, p)
		}
		if f.name != "" && (in == "" || f.Tag.Get("json") != "") {
			bodyFields = append(bodyFields, f)
		}
	}
	if !hasBody || len(bodyFields) == 0 {
		return params, nil, false
	}
	for _, f := range bodyFields {
		required = required || f.required(true)
	}
	if len(params) == 0 {
		return nil, g.schema(t, true), required
	}
	return params, g.object(bodyFields, true), required
}

type field struct {
	reflect.StructField
	name     string // in JSON; empty when absent
	optional bool
	quoted   bool
}

func (f field) required(input bool) bool {
	if input {
		for _, rule := range strings.Split(f.Tag.Get("validate"), ",") {
			if rule == "dive" {
				break
			}
			if rule == "required" {
				return true
			}
		}
		return false
	}
	return !f.optional
}

// fields lists the fields as encoding/json sees them, except that rare name
// conflicts between embedded structs keep the outermost field only.
func fields(t reflect.Type) (out []field) {
	seen := map[string]bool{}
	for _, sf := range reflect.VisibleFields(t) {
		tag := sf.Tag.Get("json")
		name, opts, _ := strings.Cut(tag, ",")
		if sf.Anonymous && name == "" && deref(sf.Type).Kind() == reflect.Struct || !sf.IsExported() || hiddenBy(t, sf.Index) {
			continue
		}
		f := field{StructField: sf, name: name}
		switch {
		case tag == "-":
			f.name = ""
		case name == "":
			f.name = sf.Name
		}
		f.optional = strings.Contains(opts, "omitempty") || strings.Contains(opts, "omitzero")
		f.quoted = strings.Contains(opts, "string")
		if f.name != "" && seen[f.name] {
			continue
		}
		seen[f.name] = true
		out = append(out, f)
	}
	return out
}

// hiddenBy reports whether a promoted field sits inside an embedded struct
// that has its own JSON name, and so is not promoted in JSON.
func hiddenBy(t reflect.Type, index []int) bool {
	for i := 1; i < len(index); i++ {
		if name, _, _ := strings.Cut(t.FieldByIndex(index[:i]).Tag.Get("json"), ","); name != "" {
			return true
		}
	}
	return false
}

func (g *generator) object(fs []field, input bool) object {
	props, required := object{}, []string{}
	for _, f := range fs {
		if f.name == "" {
			continue
		}
		s := g.fieldSchema(f, input)
		if !input && !f.optional && f.Type.Kind() == reflect.Pointer { // a nil pointer is sent as null
			if t, ok := s["type"]; ok {
				s["type"] = []any{t, "null"}
			} else if len(s) > 0 {
				s = object{"anyOf": []object{s, {"type": "null"}}}
			}
		}
		if d := f.Tag.Get("doc"); d != "" {
			s["description"] = d
		}
		props[f.name] = s
		if f.required(input) {
			required = append(required, f.name)
		}
	}
	out := object{"type": "object", "properties": props}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

func (g *generator) fieldSchema(f field, input bool) object {
	if f.quoted {
		return object{"type": "string"}
	}
	s := g.schema(f.Type, input)
	rules(s, deref(f.Type), strings.Split(f.Tag.Get("validate"), ","))
	if e := f.Tag.Get("example"); e != "" {
		var v any = e
		if s["type"] != "string" {
			if err := json.Unmarshal([]byte(e), &v); err != nil {
				v = e
			}
		}
		s["examples"] = []any{v}
	}
	return s
}

func (g *generator) schema(t reflect.Type, input bool) object {
	t = deref(t)
	switch {
	case t == timeType:
		return object{"type": "string", "format": "date-time"}
	case t == rawType, t.Kind() == reflect.Interface:
		return object{}
	case t.Implements(jsonType) || reflect.PointerTo(t).Implements(jsonType):
		return object{} // only its own code knows
	case t.Implements(textType) || reflect.PointerTo(t).Implements(textType):
		return object{"type": "string"}
	}
	switch t.Kind() {
	case reflect.Bool:
		return object{"type": "boolean"}
	case reflect.Int64, reflect.Uint64:
		return object{"type": "integer", "format": "int64"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32:
		return object{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return object{"type": "number"}
	case reflect.String:
		return object{"type": "string"}
	case reflect.Slice, reflect.Array:
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			return object{"type": "string", "contentEncoding": "base64"}
		}
		return object{"type": "array", "items": g.schema(t.Elem(), input)}
	case reflect.Map:
		return object{"type": "object", "additionalProperties": g.schema(t.Elem(), input)}
	case reflect.Struct:
		if t.Name() == "" {
			return g.object(fields(t), input)
		}
		return ref(g.named(t, input))
	}
	return object{}
}

func (g *generator) named(t reflect.Type, input bool) string {
	key := component{t, input}
	if name, ok := g.names[key]; ok {
		return name
	}
	// Page[example.com/shop/users.User] becomes Page_users.User.
	base := strings.Trim(notNameChars.ReplaceAllString(packagePath.ReplaceAllString(t.Name(), ""), "_"), "_")
	pkg := t.PkgPath()[strings.LastIndex(t.PkgPath(), "/")+1:]
	candidates := []string{base, pkg + "." + base}
	if _, both := g.names[component{t, !input}]; both {
		if input {
			candidates = []string{base + "Input", pkg + "." + base + "Input"}
		} else {
			candidates = []string{base + "Output", pkg + "." + base + "Output"}
		}
	}
	name := ""
	for i := 0; name == ""; i++ {
		c := candidates[min(i, 1)]
		if i > 1 {
			c += strconv.Itoa(i)
		}
		if _, taken := g.schemas[c]; !taken && c != "Error" {
			name = c
		}
	}
	g.names[key] = name
	g.schemas[name] = object{} // reserves the name while recursive types are read
	g.schemas[name] = g.object(fields(t), input)
	return name
}

var formats = map[string]string{
	"email": "email", "url": "uri", "uri": "uri", "uuid": "uuid", "uuid4": "uuid", "ipv4": "ipv4", "ipv6": "ipv6", "hostname": "hostname",
}

// rules copies the `validate` rules that JSON Schema can express. Rules after
// dive apply to the elements.
func rules(s object, t reflect.Type, list []string) {
	for i, rule := range list {
		name, arg, _ := strings.Cut(rule, "=")
		if name == "dive" {
			if items, ok := s["items"].(object); ok {
				rules(items, deref(t.Elem()), list[i+1:])
			}
			return
		}
		if f, ok := formats[name]; ok && s["type"] == "string" {
			s["format"] = f
		}
		if name == "oneof" && !strings.Contains(arg, "'") {
			var enum []any
			for _, v := range strings.Fields(arg) {
				if s["type"] == "string" {
					enum = append(enum, v)
				} else if n, err := strconv.ParseFloat(v, 64); err == nil {
					enum = append(enum, n)
				}
			}
			s["enum"] = enum
		}
		n, err := strconv.ParseFloat(arg, 64)
		if err != nil {
			continue
		}
		low, high := "", ""
		switch s["type"] {
		case "string":
			low, high = "minLength", "maxLength"
		case "array":
			low, high = "minItems", "maxItems"
		case "integer", "number":
			low, high = "minimum", "maximum"
		default:
			continue
		}
		number := low == "minimum"
		switch name {
		case "min", "gte":
			s[low] = n
		case "max", "lte":
			s[high] = n
		case "len":
			s[low], s[high] = n, n
		case "gt":
			if number {
				s["exclusiveMinimum"] = n
			} else {
				s[low] = n + 1
			}
		case "lt":
			if number {
				s["exclusiveMaximum"] = n
			} else {
				s[high] = n - 1
			}
		}
	}
}
