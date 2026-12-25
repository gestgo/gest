package gest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
)

// Transport connects routes to the outside world. Each lives in its own Go
// module. Start must return only when the transport is ready, and must return
// an error when it cannot be, for example because the port is taken.
type Transport interface {
	// Kinds lists the route kinds this transport serves.
	Kinds() []Kind
	// Mount is called once before Start with every route of those kinds.
	Mount(rt *Runtime, routes []*Route) error
	Start(ctx context.Context) error
	// Stop stops accepting work and waits for running handlers until ctx ends.
	Stop(ctx context.Context) error
}

// InternalTransport is implemented by transports that carry work produced by
// other handlers. They start before the others and stop after them.
type InternalTransport interface {
	Transport
	Internal()
}

// ShutdownNotifier may be implemented by controllers to learn that shutdown
// has begun, before any transport stops.
type ShutdownNotifier interface {
	BeforeShutdown(ctx context.Context)
}

// Input is what a transport knows about one call.
type Input struct {
	// Decode fills the pointer it receives. Nil leaves the input zero.
	Decode func(into any) error
	Header func(name string) string
	// Raw is exposed as ExecutionContext.Raw.
	Raw any
	// Principal is set when the transport already authenticated the caller.
	Principal any
}

// Runtime executes routes on behalf of transports.
type Runtime struct {
	log       *slog.Logger
	validator Validator
	fail      func(error)
	quit      func()

	guards       []Guard
	interceptors []Interceptor
	pipes        []Pipe
	filters      []Filter
	routes       []*Route
}

// Routes returns every route of the application. It is empty until all
// controllers are built, so call it from a start hook or later.
func (rt *Runtime) Routes() []*Route { return slices.Clone(rt.routes) }

// Logger returns the application logger.
func (rt *Runtime) Logger() *slog.Logger { return rt.log }

// Fail stops the application because a running transport broke.
func (rt *Runtime) Fail(err error) { rt.fail(err) }

// Quit stops the application gracefully.
func (rt *Runtime) Quit() { rt.quit() }

// Execute runs the pipeline. A non-nil error is always a *Error.
func (rt *Runtime) Execute(ctx context.Context, r *Route, in Input) (any, error) {
	ec := &ExecutionContext{Context: ctx, route: r, header: in.Header, raw: in.Raw, principal: in.Principal}
	out, err := rt.protect(ec, func() (any, error) { return rt.run(ec, in) })
	for _, group := range [][]Filter{r.filters, rt.filters} {
		for _, f := range group {
			if err == nil {
				return out, nil
			}
			cause := err
			out, err = rt.protect(ec, func() (any, error) { return f.Catch(ec, cause) })
		}
	}
	if err == nil {
		return out, nil
	}
	e := AsError(err)
	if e.Code == CodeInternal {
		rt.log.ErrorContext(ec, "handler failed", "kind", r.kind, "route", r.name, "error", err)
	}
	return nil, e
}

func (rt *Runtime) run(ec *ExecutionContext, in Input) (any, error) {
	for _, group := range [][]Guard{rt.guards, ec.route.guards} {
		for _, g := range group {
			ok, err := g.CanActivate(ec)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, Forbidden("forbidden")
			}
		}
	}

	decode := func(into any) error {
		if in.Decode == nil {
			return nil
		}
		err := in.Decode(into)
		var e *Error
		if err != nil && !errors.As(err, &e) {
			return BadInput("malformed input").Wrap(err)
		}
		return err
	}
	prepare := func(into any) error {
		for _, group := range [][]Pipe{rt.pipes, ec.route.pipes} {
			for _, p := range group {
				if err := p.Transform(ec, into); err != nil {
					return err
				}
			}
		}
		if rt.validator == nil {
			return nil
		}
		return rt.validator.Validate(into)
	}

	next := Next(func() (any, error) { return ec.route.call(ec, decode, prepare) })
	wrap := func(is []Interceptor) {
		for i := len(is) - 1; i >= 0; i-- {
			ic, inner := is[i], next
			next = func() (any, error) { return ic.Intercept(ec, inner) }
		}
	}
	wrap(ec.route.interceptors)
	wrap(rt.interceptors)
	return next()
}

func (rt *Runtime) protect(ec *ExecutionContext, fn func() (any, error)) (out any, err error) {
	defer func() {
		if p := recover(); p != nil {
			rt.log.ErrorContext(ec, "handler panicked", "kind", ec.route.kind, "route", ec.route.name,
				"panic", p, "stack", string(debug.Stack()))
			out, err = nil, NewError(CodeInternal, "internal error").Wrap(fmt.Errorf("panic: %v", p))
		}
	}()
	return fn()
}

// ErrClosed is returned by Drainer.Begin after shutdown has begun.
var ErrClosed = Unavailable("shutting down")

// Drainer counts running work so that a transport can wait for it on Stop.
// The zero value is ready to use.
type Drainer struct {
	mu     sync.Mutex
	n      int
	closed bool
	idle   chan struct{}
}

// Begin registers one unit of work. The caller must call End when it is done.
func (d *Drainer) Begin() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return ErrClosed
	}
	d.n++
	return nil
}

// Continue is like Begin, but is also allowed during Drain while other work is
// still running. It lets draining work finish by producing more work.
func (d *Drainer) Continue() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed && d.n == 0 {
		return ErrClosed
	}
	d.n++
	return nil
}

// End marks one unit of work as done.
func (d *Drainer) End() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.n--
	if d.n == 0 && d.idle != nil {
		close(d.idle)
		d.idle = nil
	}
}

// Drain refuses new work and waits for running work until ctx ends.
func (d *Drainer) Drain(ctx context.Context) error {
	d.mu.Lock()
	d.closed = true
	if d.n == 0 {
		d.mu.Unlock()
		return nil
	}
	if d.idle == nil {
		d.idle = make(chan struct{})
	}
	idle := d.idle
	d.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("gest: stopped before running handlers finished: %w", ctx.Err())
	}
}
