// Package cqrs separates changing data (commands) from reading it (queries).
// Each command or query is a struct type with exactly one handler:
//
//	func (c *OrderHandlers) Place() gest.Route { return cqrs.OnCommand(c.orders.Place) }
//
//	order, err := cqrs.Execute[Order](ctx, bus, PlaceOrder{Item: "tea"})
//
// Handlers run at once, in the caller's goroutine, through the full pipeline of
// guards, interceptors, pipes, validation and filters. For events, use the
// event package; a saga is an event handler that executes commands.
package cqrs

import (
	"context"
	"fmt"
	"reflect"

	"github.com/gestgo/gest/package/core/gest"
)

// OnCommand declares the handler of the command type C.
func OnCommand[C, Out any](fn func(context.Context, C) (Out, error)) gest.Route {
	return gest.NewRoute(gest.KindCommand, "", name(reflect.TypeFor[C]()), fn)
}

// OnQuery declares the handler of the query type Q.
func OnQuery[Q, Out any](fn func(context.Context, Q) (Out, error)) gest.Route {
	return gest.NewRoute(gest.KindQuery, "", name(reflect.TypeFor[Q]()), fn)
}

func name(t reflect.Type) string {
	if t.Name() != "" && t.PkgPath() != "" {
		return t.PkgPath() + "." + t.Name()
	}
	return t.String()
}

// Module exports *Bus everywhere.
func Module() *gest.Module {
	return gest.NewModule("cqrs", gest.Global(), gest.Transports(New), gest.Exports[*Bus]())
}

// Bus finds the handler of a command or query.
type Bus struct {
	rt     *gest.Runtime
	routes map[gest.Kind]map[string]*gest.Route
	drain  gest.Drainer
}

// New creates a bus. Most applications use Module instead.
func New() *Bus { return &Bus{} }

// Kinds implements gest.Transport.
func (b *Bus) Kinds() []gest.Kind { return []gest.Kind{gest.KindCommand, gest.KindQuery} }

// Internal implements gest.InternalTransport.
func (b *Bus) Internal() {}

// Mount implements gest.Transport.
func (b *Bus) Mount(rt *gest.Runtime, routes []*gest.Route) error {
	b.rt, b.routes = rt, map[gest.Kind]map[string]*gest.Route{gest.KindCommand: {}, gest.KindQuery: {}}
	for _, r := range routes {
		t := r.In()
		if t.Kind() != reflect.Struct || t.Name() == "" || t == reflect.TypeFor[gest.Empty]() {
			return fmt.Errorf("%s: a %s must be a named struct type, not %s", r.Name(), r.Kind(), t)
		}
		b.routes[r.Kind()][r.Pattern()] = r
	}
	return nil
}

// Start implements gest.Transport.
func (b *Bus) Start(context.Context) error { return nil }

// Stop waits for running handlers.
func (b *Bus) Stop(ctx context.Context) error { return b.drain.Drain(ctx) }

// Execute runs the handler of a command and returns its result. Use gest.Empty
// for commands without one.
func Execute[Out any](ctx context.Context, b *Bus, command any) (Out, error) {
	return dispatch[Out](ctx, b, gest.KindCommand, command)
}

// Ask runs the handler of a query and returns its answer.
func Ask[Out any](ctx context.Context, b *Bus, query any) (Out, error) {
	return dispatch[Out](ctx, b, gest.KindQuery, query)
}

func dispatch[Out any](ctx context.Context, b *Bus, kind gest.Kind, in any) (Out, error) {
	var zero Out
	if b.rt == nil {
		return zero, gest.Unavailable("the application has not started")
	}
	if in == nil {
		return zero, fmt.Errorf("cqrs: nil %s", kind)
	}
	r := b.routes[kind][name(reflect.TypeOf(in))]
	if r == nil {
		return zero, fmt.Errorf("cqrs: no handler for %s %T", kind, in)
	}
	// Checked before running, so a mistake here cannot follow a side effect.
	if !r.Out().AssignableTo(reflect.TypeFor[Out]()) {
		return zero, fmt.Errorf("cqrs: %s returns %s, not %s", r.Name(), r.Out(), reflect.TypeFor[Out]())
	}
	if err := b.drain.Continue(); err != nil {
		return zero, err
	}
	defer b.drain.End()
	input := gest.Input{Raw: in, Decode: func(into any) error {
		reflect.ValueOf(into).Elem().Set(reflect.ValueOf(in))
		return nil
	}}
	if ec, ok := gest.FromContext(ctx); ok { // the caller's identity carries over
		input.Principal, input.Header = ec.Principal(), ec.Header
	}
	out, err := b.rt.Execute(ctx, r, input)
	if err != nil {
		return zero, err
	}
	typed, ok := out.(Out)
	if !ok && out != nil { // an interceptor or filter replaced the result
		return zero, fmt.Errorf("cqrs: %s produced %T, not %s", r.Name(), out, reflect.TypeFor[Out]())
	}
	return typed, nil
}
