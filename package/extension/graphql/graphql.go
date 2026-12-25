// Package graphql serves gest routes as a GraphQL API. The schema is derived
// from Go types; there is no schema file and no code generation.
//
//   - Structs become object types, and arguments when used as input.
//   - Fields use their JSON names. `graphql:"-"` hides a field, `graphql:"ID"`
//     gives it the type ID, and `doc:"..."` describes it.
//   - Pointers may be null; everything else may not. Arguments are optional
//     unless `validate` says required.
//
// Subscriptions are not supported; use the ws package to push data.
package graphql

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"reflect"
	"strconv"

	"github.com/graphql-go/graphql"
	"github.com/graphql-go/graphql/gqlerrors"
	"github.com/graphql-go/graphql/language/ast"
	"github.com/graphql-go/graphql/language/parser"
	"github.com/graphql-go/graphql/language/source"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/httpserver"
)

const (
	query    = "query"
	mutation = "mutation"
	field    = "field"
)

type (
	parentKey     struct{} // context key of the parent object
	parentTypeKey struct{} // route metadata
	docKey        struct{}
)

// Query declares a field of the Query type.
func Query[In, Out any](name string, fn func(context.Context, In) (Out, error)) gest.Route {
	return gest.NewRoute(gest.KindGraphQL, query, name, fn)
}

// Mutation declares a field of the Mutation type.
func Mutation[In, Out any](name string, fn func(context.Context, In) (Out, error)) gest.Route {
	return gest.NewRoute(gest.KindGraphQL, mutation, name, fn)
}

// Field adds a field to the object type of the struct Parent, computed only
// when a client asks for it. It runs once per object, so a list of 100 objects
// means 100 calls: load what you can in the parent, or cache.
func Field[Parent, In, Out any](name string, fn func(context.Context, *Parent, In) (Out, error)) gest.Route {
	parent := reflect.TypeFor[Parent]()
	return gest.NewRoute(gest.KindGraphQL, field, parent.String()+"."+name, func(ctx context.Context, in In) (Out, error) {
		p, ok := ctx.Value(parentKey{}).(*Parent)
		if !ok {
			var zero Out
			return zero, errors.New("graphql: field handlers need a parent object")
		}
		return fn(ctx, p, in)
	}).With(gest.Meta(parentTypeKey{}, fieldOf{parent, name}))
}

type fieldOf struct {
	parent reflect.Type
	name   string
}

// Description documents a query, mutation or field in the schema.
func Description(s string) gest.Option { return gest.Meta(docKey{}, s) }

// Config configures the GraphQL server.
type Config struct {
	// Host defaults to all interfaces.
	Host string
	// Port to listen on; 0 picks a free port. It is ignored with NoListen.
	Port int
	// Path of the endpoint. The default is "/graphql".
	Path string
	// NoListen starts no server. Mount the *Server yourself, for example with
	// echo.Config.Handlers.
	NoListen bool
	// NoIntrospection hides the schema from clients.
	NoIntrospection bool
	// MaxDepth bounds how deep queries nest. The default is 12.
	MaxDepth int
	// MaxFields bounds the fields in one request, counting every use of a
	// fragment. The default is 1000.
	MaxFields int
	// BodyLimit bounds requests in bytes. The default is 1 MiB. The query text
	// itself is limited to 32 KiB, as checking it is costly.
	BodyLimit int64
}

const queryLimit = 32 << 10

// Module serves the application's GraphQL routes and exports *Server.
func Module(cfg Config) *gest.Module { return ModuleFrom(gest.Value(cfg)) }

// ModuleFrom is Module with a Config built from injected dependencies.
func ModuleFrom(ctor any, imports ...*gest.Module) *gest.Module {
	return gest.NewModule("graphql", gest.Global(), gest.Imports(imports...),
		gest.Providers(ctor), gest.Transports(New), gest.Exports[*Server]())
}

// Server is the GraphQL transport.
type Server struct {
	cfg    Config
	rt     *gest.Runtime
	schema graphql.Schema
	http   httpserver.Server
	drain  gest.Drainer
}

// New creates the transport. Most applications use Module instead.
func New(cfg Config) *Server {
	if cfg.Path == "" {
		cfg.Path = "/graphql"
	}
	if cfg.MaxDepth <= 0 {
		cfg.MaxDepth = 12
	}
	if cfg.MaxFields <= 0 {
		cfg.MaxFields = 1000
	}
	if cfg.BodyLimit <= 0 {
		cfg.BodyLimit = 1 << 20
	}
	return &Server{cfg: cfg}
}

// Addr returns the bound address, or nil when not listening.
func (s *Server) Addr() net.Addr { return s.http.Addr() }

// Kinds implements gest.Transport.
func (s *Server) Kinds() []gest.Kind { return []gest.Kind{gest.KindGraphQL} }

// Mount builds the schema, so that mistakes stop the application.
func (s *Server) Mount(rt *gest.Runtime, routes []*gest.Route) (err error) {
	s.rt = rt
	if len(routes) == 0 {
		return nil
	}
	s.schema, err = s.build(routes)
	return err
}

// Start implements gest.Transport.
func (s *Server) Start(ctx context.Context) error {
	if s.cfg.NoListen {
		return nil
	}
	mux := http.NewServeMux()
	mux.Handle(s.cfg.Path, s)
	return s.http.Start(ctx, s.rt, net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port)), mux)
}

// Stop implements gest.Transport.
func (s *Server) Stop(ctx context.Context) error {
	return errors.Join(s.drain.Drain(ctx), s.http.Shutdown(ctx))
}

type request struct {
	Query         string         `json:"query"`
	OperationName string         `json:"operationName"`
	Variables     map[string]any `json:"variables"`
}

// ServeHTTP answers POST requests with a JSON body.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := s.drain.Begin(); err != nil {
		s.refuse(w, http.StatusServiceUnavailable, "shutting down")
		return
	}
	defer s.drain.End()
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		s.refuse(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	// Browsers cannot send this type to another site without asking it first,
	// which protects against forged requests.
	if t, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); t != "application/json" {
		s.refuse(w, http.StatusUnsupportedMediaType, "send application/json")
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.cfg.BodyLimit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.refuse(w, http.StatusRequestEntityTooLarge, "request too large")
			return
		}
		s.refuse(w, http.StatusBadRequest, "unreadable body")
		return
	}
	var req request
	if err := json.Unmarshal(b, &req); err != nil {
		s.refuse(w, http.StatusBadRequest, "malformed JSON")
		return
	}
	if len(req.Query) > queryLimit {
		s.refuse(w, http.StatusRequestEntityTooLarge, "query too long")
		return
	}
	result, status := s.do(r, req)
	s.write(w, status, result)
}

func (s *Server) refuse(w http.ResponseWriter, status int, message string) {
	s.write(w, status, &graphql.Result{Errors: gqlerrors.FormatErrors(errors.New(message))})
}

func (s *Server) write(w http.ResponseWriter, status int, result *graphql.Result) {
	b, err := json.Marshal(result)
	if err != nil {
		s.rt.Logger().Error("encode graphql result", "error", err)
		status, b = http.StatusInternalServerError, []byte(`{"data":null,"errors":[{"message":"internal error"}]}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

type requestKey struct{}

func (s *Server) do(r *http.Request, req request) (*graphql.Result, int) {
	failed := func(errs ...gqlerrors.FormattedError) (*graphql.Result, int) {
		return &graphql.Result{Errors: errs}, http.StatusBadRequest
	}
	doc, err := parser.Parse(parser.ParseParams{Source: source.NewSource(&source.Source{Body: []byte(req.Query), Name: "request"})})
	if err != nil {
		return failed(gqlerrors.FormatError(err))
	}
	if err := s.precheck(doc); err != nil {
		return failed(gqlerrors.FormatError(err))
	}
	if v := graphql.ValidateDocument(&s.schema, doc, nil); !v.IsValid {
		return failed(v.Errors...)
	}
	if err := s.limit(doc); err != nil { // after validation, which rejects circular fragments
		return failed(gqlerrors.FormatError(err))
	}
	return graphql.Execute(graphql.ExecuteParams{Schema: s.schema, AST: doc, OperationName: req.OperationName,
		Args: req.Variables, Context: context.WithValue(r.Context(), requestKey{}, r)}), http.StatusOK
}

// precheck bounds the work of validation, which compares fields in pairs.
func (s *Server) precheck(doc *ast.Document) error {
	count, operations := 0, 0
	var walk func(set *ast.SelectionSet)
	walk = func(set *ast.SelectionSet) {
		if set == nil {
			return
		}
		count += len(set.Selections)
		for _, sel := range set.Selections {
			switch x := sel.(type) {
			case *ast.Field:
				walk(x.SelectionSet)
			case *ast.InlineFragment:
				walk(x.SelectionSet)
			}
		}
	}
	for _, d := range doc.Definitions {
		switch x := d.(type) {
		case *ast.OperationDefinition:
			operations++
			walk(x.SelectionSet)
		case *ast.FragmentDefinition:
			walk(x.SelectionSet)
		}
	}
	if operations == 0 {
		return errors.New("the request contains no operation")
	}
	if count > s.cfg.MaxFields {
		return s.tooMany()
	}
	return nil
}

func (s *Server) tooMany() error {
	return fmt.Errorf("query selects more than %d fields", s.cfg.MaxFields)
}

// limit refuses documents that are small to send but expensive to answer.
func (s *Server) limit(doc *ast.Document) error {
	fragments := map[string]*ast.FragmentDefinition{}
	for _, d := range doc.Definitions {
		if f, ok := d.(*ast.FragmentDefinition); ok {
			fragments[f.Name.Value] = f
		}
	}
	count := 0
	var walk func(set *ast.SelectionSet, depth int) error
	walk = func(set *ast.SelectionSet, depth int) error {
		if set == nil {
			return nil
		}
		if depth > s.cfg.MaxDepth {
			return fmt.Errorf("query is nested deeper than %d", s.cfg.MaxDepth)
		}
		for _, sel := range set.Selections {
			// Fragments count too, or nested empty ones would cost nothing.
			if count++; count > s.cfg.MaxFields {
				return s.tooMany()
			}
			var err error
			switch x := sel.(type) {
			case *ast.Field:
				if x.Name.Value == "__schema" || x.Name.Value == "__type" {
					if s.cfg.NoIntrospection {
						return errors.New("introspection is disabled")
					}
					err = walk(x.SelectionSet, depth-10) // tools ask for deeply nested types
				} else {
					err = walk(x.SelectionSet, depth+1)
				}
			case *ast.InlineFragment:
				err = walk(x.SelectionSet, depth)
			case *ast.FragmentSpread:
				if f := fragments[x.Name.Value]; f != nil {
					err = walk(f.SelectionSet, depth)
				}
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	for _, d := range doc.Definitions {
		if op, ok := d.(*ast.OperationDefinition); ok {
			if err := walk(op.SelectionSet, 1); err != nil {
				return err
			}
		}
	}
	return nil
}

// callError adds the error code, as "extensions", to a GraphQL error.
type callError struct{ e *gest.Error }

func (c callError) Error() string { return c.e.Message }

// Extensions implements gqlerrors.ExtendedError.
func (c callError) Extensions() map[string]any {
	out := map[string]any{"code": c.e.Code}
	if c.e.Details != nil {
		out["details"] = c.e.Details
	}
	return out
}

func (s *Server) resolver(r *gest.Route) graphql.FieldResolveFn {
	return func(p graphql.ResolveParams) (any, error) {
		ctx := p.Context
		if f, ok := r.Value(parentTypeKey{}).(fieldOf); ok {
			parent := reflect.New(f.parent)
			src := reflect.ValueOf(p.Source)
			for src.Kind() == reflect.Pointer {
				src = src.Elem()
			}
			parent.Elem().Set(src)
			ctx = context.WithValue(ctx, parentKey{}, parent.Interface())
		}
		in := gest.Input{Raw: p, Decode: func(into any) error {
			if len(p.Args) == 0 {
				return nil
			}
			b, err := json.Marshal(p.Args)
			if err != nil {
				return err
			}
			return json.Unmarshal(b, into)
		}}
		if req, ok := ctx.Value(requestKey{}).(*http.Request); ok {
			in.Header = req.Header.Get
		}
		out, err := s.rt.Execute(ctx, r, in)
		if err != nil {
			return nil, callError{gest.AsError(err)}
		}
		if _, empty := out.(gest.Empty); empty {
			return true, nil
		}
		return output(reflect.ValueOf(out)), nil
	}
}
