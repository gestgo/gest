// Package mcp exposes gest routes as Model Context Protocol tools.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/httpserver"
)

type toolKey struct{}

// Tool declares a tool. The input schema is generated from In, which must be a
// struct; a `jsonschema:"..."` tag is the description of
// a field, and fields without `json:",omitempty"` are required. opts are
// mcp-go tool options, for example mcp.WithReadOnlyHintAnnotation(true).
func Tool[In, Out any](name, description string, fn func(context.Context, In) (Out, error), opts ...mcp.ToolOption) gest.Route {
	all := append([]mcp.ToolOption{mcp.WithDescription(description), mcp.WithInputSchema[In]()}, opts...)
	return gest.NewRoute(gest.KindMCP, "", name, fn).With(gest.Meta(toolKey{}, mcp.NewTool(name, all...)))
}

// Transport selects how clients connect.
type Transport string

// Supported transports.
const (
	// Stdio talks over stdin and stdout. Nothing else may write to stdout.
	Stdio Transport = "stdio"
	// HTTP is the Streamable HTTP transport.
	HTTP Transport = "http"
)

// Config configures the MCP server.
type Config struct {
	Name    string
	Version string
	// Transport defaults to Stdio.
	Transport Transport
	// Host defaults to 127.0.0.1. Tools can be powerful: add authentication
	// before listening on other interfaces.
	Host string
	// Port to listen on. 0 picks a free port; see Server.Addr.
	Port int
	// Path of the HTTP endpoint. The default is "/mcp".
	Path string
	// NoListen starts no HTTP server. Mount the *Server yourself.
	NoListen bool
	// Configure adds resources and prompts.
	Configure func(*server.MCPServer)
	// Stdin and Stdout replace the process streams, for tests.
	Stdin  io.Reader
	Stdout io.Writer
}

// Module serves the application's tools and exports *Server.
func Module(cfg Config) *gest.Module { return ModuleFrom(gest.Value(cfg)) }

// ModuleFrom is Module with a Config built from injected dependencies.
func ModuleFrom(ctor any, imports ...*gest.Module) *gest.Module {
	return gest.NewModule("mcp", gest.Global(), gest.Imports(imports...),
		gest.Providers(ctor), gest.Transports(New), gest.Exports[*Server]())
}

// Server is the MCP transport.
type Server struct {
	cfg    Config
	rt     *gest.Runtime
	mcp    *server.MCPServer
	stream *server.StreamableHTTPServer
	http   httpserver.Server
	drain  gest.Drainer
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

// New creates the transport. Most applications use Module instead.
func New(cfg Config) (*Server, error) {
	if cfg.Transport == "" {
		cfg.Transport = Stdio
	}
	if cfg.Transport != Stdio && cfg.Transport != HTTP {
		return nil, fmt.Errorf("mcp: unknown transport %q", cfg.Transport)
	}
	if cfg.Host == "" {
		cfg.Host = "127.0.0.1"
	}
	if cfg.Path == "" {
		cfg.Path = "/mcp"
	}
	if cfg.Stdin == nil {
		cfg.Stdin = os.Stdin
	}
	if cfg.Stdout == nil {
		cfg.Stdout = os.Stdout
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{cfg: cfg, ctx: ctx, cancel: cancel, mcp: server.NewMCPServer(cfg.Name, cfg.Version)}
	s.stream = server.NewStreamableHTTPServer(s.mcp)
	return s, nil
}

// MCP returns the underlying server.
func (s *Server) MCP() *server.MCPServer { return s.mcp }

// Addr returns the bound address, or nil when not listening.
func (s *Server) Addr() net.Addr { return s.http.Addr() }

// ServeHTTP serves the Streamable HTTP endpoint.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.stream.ServeHTTP(w, r) }

// Kinds implements gest.Transport.
func (s *Server) Kinds() []gest.Kind { return []gest.Kind{gest.KindMCP} }

// Mount implements gest.Transport.
func (s *Server) Mount(rt *gest.Runtime, routes []*gest.Route) error {
	s.rt = rt
	for _, r := range routes {
		tool, ok := r.Value(toolKey{}).(mcp.Tool)
		if !ok {
			return fmt.Errorf("%s: declare tools with mcp.Tool", r.Name())
		}
		in := r.In()
		if in.Kind() == reflect.Pointer {
			in = in.Elem()
		}
		if in.Kind() != reflect.Struct {
			return fmt.Errorf("%s: tool input must be a struct, not %s", r.Name(), r.In())
		}
		if tool.RawInputSchema == nil { // mcp-go only prints the reason
			return fmt.Errorf("%s: cannot generate an input schema from %s; a jsonschema tag must be a plain description", r.Name(), r.In())
		}
		s.mcp.AddTool(tool, s.handler(r))
	}
	if s.cfg.Configure != nil {
		s.cfg.Configure(s.mcp)
	}
	return nil
}

func (s *Server) handler(r *gest.Route) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if err := s.drain.Begin(); err != nil {
			return failure(gest.AsError(err)), nil
		}
		defer s.drain.End()
		out, err := s.rt.Execute(ctx, r, gest.Input{Header: req.Header.Get, Raw: req, Decode: func(into any) error {
			b, err := json.Marshal(req.GetRawArguments())
			if err != nil || string(b) == "null" {
				return err
			}
			return json.Unmarshal(b, into)
		}})
		if err != nil {
			return failure(gest.AsError(err)), nil
		}
		switch v := out.(type) {
		case gest.Empty:
			return mcp.NewToolResultText("ok"), nil
		case string:
			return mcp.NewToolResultText(v), nil
		case *mcp.CallToolResult: // images, resources and other rich content
			return v, nil
		}
		b, err := json.Marshal(out)
		if err != nil {
			s.rt.Logger().Error("encode tool result", "route", r.Name(), "error", err)
			return failure(gest.NewError(gest.CodeInternal, "internal error")), nil
		}
		if len(b) > 0 && b[0] == '{' { // structured content must be an object
			return mcp.NewToolResultStructured(out, string(b)), nil
		}
		return mcp.NewToolResultText(string(b)), nil
	}
}

// failure reports the error as a tool result, which the model can read and
// react to, rather than as a protocol error.
func failure(e *gest.Error) *mcp.CallToolResult {
	b, err := json.Marshal(e)
	if err != nil {
		b = []byte(e.Message)
	}
	return mcp.NewToolResultError(string(b))
}

// Start implements gest.Transport.
func (s *Server) Start(ctx context.Context) error {
	if s.cfg.Transport == HTTP {
		if s.cfg.NoListen {
			return nil
		}
		mux := http.NewServeMux()
		mux.Handle(s.cfg.Path, s)
		return s.http.Start(ctx, s.rt, net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port)), mux)
	}
	s.done = make(chan struct{})
	go func() {
		defer close(s.done)
		err := server.NewStdioServer(s.mcp).Listen(s.ctx, s.cfg.Stdin, s.cfg.Stdout)
		if s.ctx.Err() != nil {
			return
		}
		if err != nil && !errors.Is(err, io.EOF) {
			s.rt.Fail(fmt.Errorf("mcp stdio: %w", err))
			return
		}
		s.rt.Quit() // the client closed stdin
	}()
	return nil
}

// Stop waits for running tools, then disconnects clients.
func (s *Server) Stop(ctx context.Context) error {
	defer s.cancel()
	err := s.drain.Drain(ctx)
	// The last results are written after their handlers return. Give them a
	// moment; clients that keep an event stream open are then cut off.
	grace, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if s.cfg.Transport == HTTP {
		_ = s.http.Shutdown(grace)
		return err
	}
	if s.done != nil {
		select {
		case <-s.done:
		case <-time.After(100 * time.Millisecond):
		}
	}
	return err
}
