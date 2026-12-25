package gest

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"go.uber.org/fx"
)

// Module groups providers and controllers. Create it once with NewModule and
// import the same pointer wherever it is needed.
type Module struct {
	name        string
	global      bool
	imports     []*Module
	providers   []any
	controllers []any
	enhancers   []any
	transports  []any
	exports     []reflect.Type
}

// ModuleOption configures a Module.
type ModuleOption func(*Module)

// NewModule creates a module.
func NewModule(name string, opts ...ModuleOption) *Module {
	m := &Module{name: name}
	for _, o := range opts {
		o(m)
	}
	return m
}

// Name returns the module's name.
func (m *Module) Name() string { return m.name }

// Imports makes the exported providers of other modules available.
func Imports(ms ...*Module) ModuleOption {
	return func(m *Module) { m.imports = append(m.imports, ms...) }
}

// Providers registers constructors. A constructor's parameters are injected;
// it returns one or more values and optionally an error.
func Providers(ctors ...any) ModuleOption {
	return func(m *Module) { m.providers = append(m.providers, ctors...) }
}

// Controllers registers controller constructors.
func Controllers(ctors ...any) ModuleOption {
	return func(m *Module) { m.controllers = append(m.controllers, ctors...) }
}

// Enhancers registers constructors of guards, interceptors, pipes or filters
// that apply to every route of the application.
func Enhancers(ctors ...any) ModuleOption {
	return func(m *Module) { m.enhancers = append(m.enhancers, ctors...) }
}

// Transports registers transport constructors. The constructed value is also
// a provider of the module.
func Transports(ctors ...any) ModuleOption {
	return func(m *Module) { m.transports = append(m.transports, ctors...) }
}

// Exports makes the provider of T available to modules that import this one.
func Exports[T any]() ModuleOption {
	return func(m *Module) { m.exports = append(m.exports, reflect.TypeFor[T]()) }
}

// Global makes the module's exports available everywhere without an import.
func Global() ModuleOption { return func(m *Module) { m.global = true } }

// Value returns a constructor that provides v as T.
func Value[T any](v T) func() T { return func() T { return v } }

// As wraps a constructor so that its first result is provided as interface I.
func As[I any](ctor any) any {
	want := reflect.TypeFor[I]()
	v := reflect.ValueOf(ctor)
	if v.Kind() != reflect.Func || v.Type().NumOut() == 0 || !v.Type().Out(0).AssignableTo(want) {
		panic(fmt.Sprintf("gest: %T does not construct a %s", ctor, want))
	}
	return mapFirst(v, want, func(r reflect.Value) reflect.Value { return r })
}

// mapFirst returns ctor with its first result converted by f to type out.
func mapFirst(ctor reflect.Value, out reflect.Type, f func(reflect.Value) reflect.Value) any {
	t := ctor.Type()
	in := make([]reflect.Type, t.NumIn())
	for i := range in {
		in[i] = t.In(i)
	}
	outs := []reflect.Type{out}
	for i := 1; i < t.NumOut(); i++ {
		outs = append(outs, t.Out(i))
	}
	return reflect.MakeFunc(reflect.FuncOf(in, outs, false), func(args []reflect.Value) []reflect.Value {
		res := ctor.Call(args)
		wrapped := reflect.New(out).Elem()
		wrapped.Set(f(res[0]))
		res[0] = wrapped
		return res
	}).Interface()
}

var (
	errorType = reflect.TypeFor[error]()
	fxInType  = reflect.TypeFor[fx.In]()
	fxOutType = reflect.TypeFor[fx.Out]()
)

// component is one value collected through an fx group. Groups are unordered,
// so index restores declaration order.
type component struct {
	index int
	value any
}

type componentOut struct {
	fx.Out
	C component `group:"gest.components"`
}

func collect(ctor any, index int) any {
	return mapFirst(reflect.ValueOf(ctor), reflect.TypeFor[componentOut](), func(r reflect.Value) reflect.Value {
		return reflect.ValueOf(componentOut{C: component{index: index, value: r.Interface()}})
	})
}

type graph struct {
	options []fx.Option
	count   int
}

// compile checks module boundaries and translates the tree to fx options.
// Overrides replace every provider of the same type.
func compile(root *Module, overrides []any, skipTransports bool) (*graph, error) {
	if root == nil {
		return nil, errors.New("gest: root module is nil")
	}
	var order []*Module
	seen := map[*Module]bool{}
	var errs []error
	var walk func(m *Module)
	walk = func(m *Module) {
		if seen[m] {
			return
		}
		seen[m] = true
		for _, i := range m.imports {
			if i == nil {
				errs = append(errs, fmt.Errorf("module %q imports a nil module; check for a package initialisation cycle", m.name))
				continue
			}
			walk(i)
		}
		order = append(order, m)
	}
	walk(root)

	g := &graph{}
	overridden := map[reflect.Type]bool{}
	for _, c := range overrides {
		if err := checkCtor(c); err != nil {
			errs = append(errs, fmt.Errorf("override: %w", err))
			continue
		}
		for _, t := range outputs(c) {
			overridden[t] = true
		}
		g.options = append(g.options, fx.Provide(c))
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	owner := map[reflect.Type]*Module{}
	owned := map[*Module]map[reflect.Type]bool{}
	for _, m := range order {
		owned[m] = map[reflect.Type]bool{}
		for _, c := range concat(m.providers, m.transports) {
			if err := checkCtor(c); err != nil {
				errs = append(errs, fmt.Errorf("module %q: %w", m.name, err))
				continue
			}
			replaced := false
			for _, t := range outputs(c) {
				if prev := owner[t]; prev != nil {
					errs = append(errs, fmt.Errorf("module %q provides %s, which module %q already provides", m.name, t, prev.name))
				}
				owner[t] = m
				owned[m][t] = true
				replaced = replaced || overridden[t]
			}
			if replaced {
				for _, t := range outputs(c) {
					if !overridden[t] {
						errs = append(errs, fmt.Errorf("override replaces only part of a constructor in module %q: %s is missing", m.name, t))
					}
				}
				continue
			}
			g.options = append(g.options, fx.Provide(c))
		}
		for _, c := range concat(m.controllers, m.enhancers) {
			if err := checkCtor(c); err != nil {
				errs = append(errs, fmt.Errorf("module %q: %w", m.name, err))
			}
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	everywhere := map[reflect.Type]bool{}
	for _, m := range order {
		if m.global {
			for _, t := range m.exports {
				everywhere[t] = true
			}
		}
	}
	for _, m := range order {
		visible := map[reflect.Type]bool{}
		for t := range owned[m] {
			visible[t] = true
		}
		for _, i := range m.imports {
			for _, t := range i.exports {
				visible[t] = true
			}
		}
		for _, t := range m.exports {
			if !visible[t] {
				errs = append(errs, fmt.Errorf("module %q exports %s but neither provides nor imports it", m.name, t))
			}
		}
		for _, c := range concat(concat(m.providers, m.transports), concat(m.controllers, m.enhancers)) {
			for _, t := range inputs(c) {
				if p := owner[t]; p != nil && !visible[t] && !everywhere[t] {
					errs = append(errs, fmt.Errorf("module %q: %s needs %s, which module %q does not make available here; export it there and import the module",
						m.name, reflect.TypeOf(c), t, p.name))
				}
			}
		}
		for _, c := range m.controllers {
			g.options = append(g.options, fx.Provide(collect(c, g.count)))
			g.count++
		}
		for _, c := range m.enhancers {
			g.options = append(g.options, fx.Provide(collect(c, g.count)))
			g.count++
		}
		for _, c := range m.transports {
			t := reflect.TypeOf(c).Out(0)
			if skipTransports && !t.Implements(reflect.TypeFor[InternalTransport]()) {
				continue
			}
			identity := reflect.MakeFunc(reflect.FuncOf([]reflect.Type{t}, []reflect.Type{t}, false),
				func(a []reflect.Value) []reflect.Value { return a }).Interface()
			g.options = append(g.options, fx.Provide(collect(identity, g.count)))
			g.count++
		}
	}
	return g, errors.Join(errs...)
}

func checkCtor(c any) error {
	t := reflect.TypeOf(c)
	switch {
	case t == nil || t.Kind() != reflect.Func:
		return fmt.Errorf("%v is not a constructor function; wrap plain values with gest.Value", t)
	case reflect.ValueOf(c).IsNil():
		return fmt.Errorf("constructor %s is nil", t)
	case t.IsVariadic():
		return fmt.Errorf("constructor %s must not be variadic", t)
	case t.NumOut() == 0 || t.Out(0) == errorType:
		return fmt.Errorf("constructor %s returns no value", t)
	}
	return nil
}

func inputs(c any) (ts []reflect.Type) {
	t := reflect.TypeOf(c)
	for i := 0; i < t.NumIn(); i++ {
		ts = append(ts, expand(t.In(i), fxInType)...)
	}
	return ts
}

func outputs(c any) (ts []reflect.Type) {
	t := reflect.TypeOf(c)
	for i := 0; i < t.NumOut(); i++ {
		if t.Out(i) != errorType {
			ts = append(ts, expand(t.Out(i), fxOutType)...)
		}
	}
	return ts
}

// expand lists the plain fields of fx.In and fx.Out structs. Named and grouped
// fields are keyed differently by fx, which checks them itself.
func expand(t, marker reflect.Type) (ts []reflect.Type) {
	if t.Kind() != reflect.Struct {
		return []reflect.Type{t}
	}
	embedded := false
	for i := 0; i < t.NumField(); i++ {
		if f := t.Field(i); f.Anonymous && f.Type == marker {
			embedded = true
		}
	}
	if !embedded {
		return []reflect.Type{t}
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Type == marker || !f.IsExported() || strings.Contains(string(f.Tag), "name:") || strings.Contains(string(f.Tag), "group:") {
			continue
		}
		ts = append(ts, expand(f.Type, marker)...)
	}
	return ts
}
