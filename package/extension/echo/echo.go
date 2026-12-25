// Package echo serves gest HTTP routes with the Echo framework.
package echo

import (
	"context"
	"errors"
	"net"
	"net/http"
	"reflect"
	"regexp"
	"strconv"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/httpserver"
)

// Config configures the HTTP server.
type Config struct {
	Host string
	// Port to listen on. 0 picks a free port; see Server.Addr.
	Port int
	// BodyLimit bounds request bodies. The default is "4M".
	BodyLimit string
	// Prefix is prepended to every route, for example "/api".
	Prefix string
	// Middleware runs before routing-level guards, on every request.
	Middleware []echo.MiddlewareFunc
	// Handlers mounts plain handlers, such as a ws.Server, on fixed paths.
	Handlers map[string]http.Handler
	// Configure gives access to Echo itself.
	Configure func(*echo.Echo)
}

// Module serves the application's HTTP routes.
func Module(cfg Config) *gest.Module { return ModuleFrom(gest.Value(cfg)) }

// ModuleFrom is Module with a Config built from injected dependencies. ctor
// returns a Config; imports must export what it needs.
func ModuleFrom(ctor any, imports ...*gest.Module) *gest.Module {
	return gest.NewModule("echo", gest.Global(), gest.Imports(imports...),
		gest.Providers(ctor), gest.Transports(New), gest.Exports[*Server]())
}

// Server is the HTTP transport.
type Server struct {
	cfg  Config
	echo *echo.Echo
	rt   *gest.Runtime
	http httpserver.Server
}

// New creates the transport. Most applications use Module instead.
func New(cfg Config) *Server {
	e := echo.New()
	e.HideBanner, e.HidePort = true, true
	return &Server{cfg: cfg, echo: e}
}

// Echo returns the underlying instance.
func (s *Server) Echo() *echo.Echo { return s.echo }

// Addr returns the bound address, or nil before the application started.
func (s *Server) Addr() net.Addr { return s.http.Addr() }

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.echo.ServeHTTP(w, r) }

// Kinds implements gest.Transport.
func (s *Server) Kinds() []gest.Kind { return []gest.Kind{gest.KindHTTP} }

var param = regexp.MustCompile(`\{([^{}/]+)\}`)

// Mount implements gest.Transport.
func (s *Server) Mount(rt *gest.Runtime, routes []*gest.Route) error {
	s.rt = rt
	limit := s.cfg.BodyLimit
	if limit == "" {
		limit = "4M"
	}
	s.echo.HTTPErrorHandler = s.handleError
	s.echo.Use(middleware.BodyLimit(limit))
	s.echo.Use(s.cfg.Middleware...)
	for path, h := range s.cfg.Handlers {
		s.echo.Any(path, echo.WrapHandler(h))
	}
	for _, r := range routes {
		s.echo.Add(r.Method(), s.cfg.Prefix+param.ReplaceAllString(r.Pattern(), ":$1"), s.handler(r))
	}
	if s.cfg.Configure != nil {
		s.cfg.Configure(s.echo)
	}
	return nil
}

func (s *Server) handler(r *gest.Route) echo.HandlerFunc {
	return func(c echo.Context) error {
		out, err := s.rt.Execute(c.Request().Context(), r, gest.Input{
			Header: c.Request().Header.Get,
			Raw:    c,
			Decode: func(into any) error { return bind(c, into) },
		})
		if err != nil {
			return err
		}
		if c.Response().Committed { // the handler wrote the response itself
			return nil
		}
		status := r.SuccessStatus()
		if _, empty := out.(gest.Empty); empty || isNil(out) {
			if status == 0 {
				status = http.StatusNoContent
			}
			return c.NoContent(status)
		}
		if status == 0 {
			status = http.StatusOK
			if r.Method() == http.MethodPost {
				status = http.StatusCreated
			}
		}
		return c.JSON(status, out)
	}
}

func isNil(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	return rv.Kind() == reflect.Pointer && rv.IsNil()
}

// bind fills into from the body, then headers, query and path. The path wins,
// so a body cannot replace the ID that the URL names.
func bind(c echo.Context, into any) error {
	b := &echo.DefaultBinder{}
	if err := b.BindBody(c, into); err != nil {
		return bindError(err)
	}
	if err := b.BindHeaders(c, into); err != nil {
		return bindError(err)
	}
	if err := b.BindQueryParams(c, into); err != nil {
		return bindError(err)
	}
	return bindError(b.BindPathParams(c, into))
}

func bindError(err error) error {
	if err == nil {
		return nil
	}
	return gest.BadInput("malformed request").Wrap(err)
}

// RawContext returns Echo's context, for responses gest cannot express such as
// files and streams. Once the handler has written a response, its return value
// is ignored.
func RawContext(ctx context.Context) (echo.Context, bool) {
	ec, ok := gest.FromContext(ctx)
	if !ok {
		return nil, false
	}
	c, ok := ec.Raw().(echo.Context)
	return c, ok
}

var statuses = map[gest.Code]int{
	gest.CodeBadInput:        http.StatusBadRequest,
	gest.CodeUnauthorized:    http.StatusUnauthorized,
	gest.CodeForbidden:       http.StatusForbidden,
	gest.CodeNotFound:        http.StatusNotFound,
	gest.CodeConflict:        http.StatusConflict,
	gest.CodeTooManyRequests: http.StatusTooManyRequests,
	gest.CodeUnavailable:     http.StatusServiceUnavailable,
	gest.CodeTimeout:         http.StatusGatewayTimeout,
	gest.CodeInternal:        http.StatusInternalServerError,
}

// ErrorBody is the JSON body of every error response.
type ErrorBody struct {
	StatusCode int       `json:"statusCode"`
	Code       gest.Code `json:"code,omitempty"`
	Message    string    `json:"message"`
	Details    any       `json:"details,omitempty"`
}

func (s *Server) handleError(err error, c echo.Context) {
	if c.Response().Committed {
		return
	}
	var body ErrorBody
	var he *echo.HTTPError
	var ge *gest.Error
	// An oversized body surfaces while binding, wrapped in a gest error.
	if errors.As(err, &he) && (!errors.As(err, &ge) || he.Code == http.StatusRequestEntityTooLarge) {
		body = ErrorBody{StatusCode: he.Code, Message: http.StatusText(he.Code)}
	} else {
		e := gest.AsError(err)
		body = ErrorBody{StatusCode: statuses[e.Code], Code: e.Code, Message: e.Message, Details: e.Details}
		if body.StatusCode == 0 {
			body.StatusCode = http.StatusInternalServerError
		}
	}
	if c.Request().Method == http.MethodHead {
		err = c.NoContent(body.StatusCode)
	} else {
		err = c.JSON(body.StatusCode, body)
	}
	if err != nil {
		s.rt.Logger().Error("write error response", "error", err)
	}
}

// Start implements gest.Transport.
func (s *Server) Start(ctx context.Context) error {
	return s.http.Start(ctx, s.rt, net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port)), s.echo)
}

// Stop implements gest.Transport.
func (s *Server) Stop(ctx context.Context) error { return s.http.Shutdown(ctx) }
