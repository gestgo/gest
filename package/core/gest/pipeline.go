package gest

import (
	"context"
	"log/slog"
	"time"
)

// ExecutionContext is the context of one handler call. It is passed to the
// handler as its context.Context; use FromContext to get it back.
type ExecutionContext struct {
	context.Context
	route     *Route
	header    func(string) string
	principal any
	raw       any
}

type ecKey struct{}

// Value implements context.Context.
func (c *ExecutionContext) Value(key any) any {
	if key == (ecKey{}) {
		return c
	}
	return c.Context.Value(key)
}

// Route returns the route being executed.
func (c *ExecutionContext) Route() *Route { return c.route }

// Header returns an HTTP header, gRPC metadata value or message header.
// Headers come from the caller and prove nothing until a guard verifies them.
func (c *ExecutionContext) Header(name string) string {
	if c.header == nil {
		return ""
	}
	return c.header(name)
}

// Raw returns the transport's own request object, such as echo.Context.
func (c *ExecutionContext) Raw() any { return c.raw }

// SetPrincipal stores the authenticated caller. Call it from an auth guard.
func (c *ExecutionContext) SetPrincipal(p any) { c.principal = p }

// Principal returns the caller stored by SetPrincipal, or nil.
func (c *ExecutionContext) Principal() any { return c.principal }

// WithValue adds a value visible to later pipeline steps and the handler.
func (c *ExecutionContext) WithValue(key, value any) {
	c.Context = context.WithValue(c.Context, key, value)
}

// FromContext returns the ExecutionContext of the running handler.
func FromContext(ctx context.Context) (*ExecutionContext, bool) {
	ec, ok := ctx.Value(ecKey{}).(*ExecutionContext)
	return ec, ok
}

// PrincipalFrom returns the authenticated caller as T.
func PrincipalFrom[T any](ctx context.Context) (T, bool) {
	if ec, ok := FromContext(ctx); ok {
		p, ok := ec.principal.(T)
		return p, ok
	}
	var zero T
	return zero, false
}

// Guard decides whether a call may proceed. Returning false is reported as
// CodeForbidden; return an error to report something else.
type Guard interface {
	CanActivate(ec *ExecutionContext) (bool, error)
}

// GuardFunc adapts a function to Guard.
type GuardFunc func(ec *ExecutionContext) (bool, error)

// CanActivate implements Guard.
func (f GuardFunc) CanActivate(ec *ExecutionContext) (bool, error) { return f(ec) }

// Next runs the rest of the pipeline.
type Next func() (any, error)

// Interceptor wraps the handler. It may change the result, or skip next.
type Interceptor interface {
	Intercept(ec *ExecutionContext, next Next) (any, error)
}

// InterceptorFunc adapts a function to Interceptor.
type InterceptorFunc func(ec *ExecutionContext, next Next) (any, error)

// Intercept implements Interceptor.
func (f InterceptorFunc) Intercept(ec *ExecutionContext, next Next) (any, error) { return f(ec, next) }

// Pipe transforms the decoded input in place. in is always a pointer.
type Pipe interface {
	Transform(ec *ExecutionContext, in any) error
}

// PipeFunc adapts a function to Pipe.
type PipeFunc func(ec *ExecutionContext, in any) error

// Transform implements Pipe.
func (f PipeFunc) Transform(ec *ExecutionContext, in any) error { return f(ec, in) }

// Filter handles an error. It returns a replacement error, or a result and a
// nil error to recover. Filters run from the route outwards: route,
// controller, then global.
type Filter interface {
	Catch(ec *ExecutionContext, err error) (any, error)
}

// FilterFunc adapts a function to Filter.
type FilterFunc func(ec *ExecutionContext, err error) (any, error)

// Catch implements Filter.
func (f FilterFunc) Catch(ec *ExecutionContext, err error) (any, error) { return f(ec, err) }

// LoggingInterceptor logs every call with its duration.
func LoggingInterceptor(log *slog.Logger) Interceptor {
	return InterceptorFunc(func(ec *ExecutionContext, next Next) (any, error) {
		start := time.Now()
		out, err := next()
		attrs := []any{"kind", ec.route.kind, "route", ec.route.name, "duration", time.Since(start)}
		if err != nil {
			attrs = append(attrs, "code", AsError(err).Code)
		}
		log.InfoContext(ec, "handled", attrs...)
		return out, err
	})
}

// TimeoutInterceptor cancels the handler's context after d. The handler must
// respect its context for the timeout to take effect.
func TimeoutInterceptor(d time.Duration) Interceptor {
	return InterceptorFunc(func(ec *ExecutionContext, next Next) (any, error) {
		parent := ec.Context
		ctx, cancel := context.WithTimeout(parent, d)
		defer func() { cancel(); ec.Context = parent }()
		ec.Context = ctx
		return next()
	})
}
