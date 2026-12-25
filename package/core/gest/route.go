package gest

import (
	"context"
	"net/http"
	"reflect"
)

// Kind identifies the transport family a route belongs to.
type Kind string

// Route kinds.
const (
	KindHTTP    Kind = "http"
	KindGRPC    Kind = "grpc"
	KindRequest Kind = "request" // request/reply over a broker
	KindEvent   Kind = "event"   // event over a broker
	KindLocal   Kind = "local"   // event inside the process
	KindCron    Kind = "cron"
	KindJob     Kind = "job"
	KindMCP     Kind = "mcp"
	KindWS      Kind = "ws"
	KindGraphQL Kind = "graphql"
	KindCommand Kind = "command" // CQRS, inside the process
	KindQuery   Kind = "query"   // CQRS, inside the process
)

// Empty is the input or output type of handlers that have none.
type Empty struct{}

// Controller marks a struct as a controller. Its `path` tag is the prefix of
// the controller's HTTP routes:
//
//	type UserController struct {
//	    gest.Controller `path:"/users"`
//	    users *UserService
//	}
type Controller struct{}

// Route describes one handler. Controllers return it from their methods; the
// zero value is not usable, create it with Get, Post, or a transport package.
type Route struct {
	kind    Kind
	method  string
	pattern string
	name    string
	in, out reflect.Type

	guards       []Guard
	interceptors []Interceptor
	pipes        []Pipe
	filters      []Filter
	meta         map[any]any

	call func(ec *ExecutionContext, decode func(any) error, prepare func(any) error) (any, error)
}

// NewRoute creates a route. It is meant for transport packages.
func NewRoute[In, Out any](kind Kind, method, pattern string, fn func(context.Context, In) (Out, error)) Route {
	if fn == nil {
		panic("gest: route " + pattern + " has a nil handler")
	}
	r := Route{
		kind: kind, method: method, pattern: pattern,
		in: reflect.TypeFor[In](), out: reflect.TypeFor[Out](),
	}
	r.call = func(ec *ExecutionContext, decode func(any) error, prepare func(any) error) (any, error) {
		var in In
		target := any(&in)
		// A pointer input (such as a protobuf message) is allocated so that
		// decoders and pipes always receive a usable pointer to the value.
		if t := reflect.TypeFor[In](); t.Kind() == reflect.Pointer {
			in = reflect.New(t.Elem()).Interface().(In)
			target = in
		}
		if err := decode(target); err != nil {
			return nil, err
		}
		if err := prepare(target); err != nil {
			return nil, err
		}
		return fn(ec, in)
	}
	return r
}

// Get declares an HTTP GET route.
func Get[In, Out any](path string, fn func(context.Context, In) (Out, error)) Route {
	return NewRoute(KindHTTP, http.MethodGet, path, fn)
}

// Post declares an HTTP POST route.
func Post[In, Out any](path string, fn func(context.Context, In) (Out, error)) Route {
	return NewRoute(KindHTTP, http.MethodPost, path, fn)
}

// Put declares an HTTP PUT route.
func Put[In, Out any](path string, fn func(context.Context, In) (Out, error)) Route {
	return NewRoute(KindHTTP, http.MethodPut, path, fn)
}

// Patch declares an HTTP PATCH route.
func Patch[In, Out any](path string, fn func(context.Context, In) (Out, error)) Route {
	return NewRoute(KindHTTP, http.MethodPatch, path, fn)
}

// Delete declares an HTTP DELETE route.
func Delete[In, Out any](path string, fn func(context.Context, In) (Out, error)) Route {
	return NewRoute(KindHTTP, http.MethodDelete, path, fn)
}

// Guards adds guards that run before the handler.
func (r Route) Guards(g ...Guard) Route { r.guards = concat(r.guards, g); return r }

// Interceptors adds interceptors that wrap the handler.
func (r Route) Interceptors(i ...Interceptor) Route {
	r.interceptors = concat(r.interceptors, i)
	return r
}

// Pipes adds pipes that transform the decoded input before validation.
func (r Route) Pipes(p ...Pipe) Route { r.pipes = concat(r.pipes, p); return r }

// Filters adds exception filters.
func (r Route) Filters(f ...Filter) Route { r.filters = concat(r.filters, f); return r }

// Option configures a route. Transport packages define their own options.
type Option func(*Route)

// With applies options.
func (r Route) With(opts ...Option) Route {
	m := make(map[any]any, len(r.meta)+len(opts))
	for k, v := range r.meta {
		m[k] = v
	}
	r.meta = m
	for _, o := range opts {
		o(&r)
	}
	return r
}

// Meta attaches metadata that guards and interceptors read with Route.Value.
// Use a private key type, as with context.WithValue.
func Meta(key, value any) Option { return func(r *Route) { r.meta[key] = value } }

// Status sets the HTTP status of a successful response.
func Status(code int) Option { return Meta(statusKey{}, code) }

type statusKey struct{}

// SuccessStatus returns the status set with Status, or 0.
func (r *Route) SuccessStatus() int { s, _ := r.meta[statusKey{}].(int); return s }

// Value returns metadata set with Meta, or nil.
func (r *Route) Value(key any) any { return r.meta[key] }

// Kind returns the transport family.
func (r *Route) Kind() Kind { return r.kind }

// Method returns the HTTP method, or "" for other kinds.
func (r *Route) Method() string { return r.method }

// Pattern returns the path, subject, method name, schedule or tool name.
func (r *Route) Pattern() string { return r.pattern }

// Name returns "Controller.Method".
func (r *Route) Name() string { return r.name }

// In returns the handler's input type.
func (r *Route) In() reflect.Type { return r.in }

// Out returns the handler's output type.
func (r *Route) Out() reflect.Type { return r.out }

func concat[T any](a, b []T) []T {
	return append(append(make([]T, 0, len(a)+len(b)), a...), b...)
}
