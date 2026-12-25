package mcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/gesttest"
	gestmcp "github.com/gestgo/gest/package/extension/mcp"
)

var quiet = gest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))

type nameDTO struct {
	Name string `json:"name" validate:"required" jsonschema:"Who to greet"`
}

func TestConformanceHTTP(t *testing.T) {
	s, err := gestmcp.New(gestmcp.Config{Name: "t", Version: "1", Transport: gestmcp.HTTP})
	if err != nil {
		t.Fatal(err)
	}
	gesttest.TestTransport(t, gesttest.Conformance{
		Modules: []*gest.Module{gest.NewModule("mcp", gest.Transports(func() *gestmcp.Server { return s }))},
		Route: func(h func(context.Context, string) (string, error)) gest.Route {
			return gestmcp.Tool("hello", "Greets someone", func(ctx context.Context, in nameDTO) (string, error) { return h(ctx, in.Name) })
		},
		Call: func(t testing.TB, role, name string) (string, gest.Code) {
			ctx := context.Background()
			c, err := client.NewStreamableHttpClient(fmt.Sprintf("http://%s/mcp", s.Addr()), transport.WithHTTPHeaders(map[string]string{"X-Role": role}))
			if err != nil {
				t.Error(err)
				return "", ""
			}
			defer c.Close()
			init := mcp.InitializeRequest{}
			init.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
			init.Params.ClientInfo = mcp.Implementation{Name: "t", Version: "1"}
			if _, err := c.Initialize(ctx, init); err != nil {
				t.Error(err)
				return "", ""
			}
			req := mcp.CallToolRequest{}
			req.Params.Name = "hello"
			req.Params.Arguments = map[string]any{"name": name}
			res, err := c.CallTool(ctx, req)
			if err != nil {
				t.Error(err)
				return "", ""
			}
			text := res.Content[0].(mcp.TextContent).Text
			if !res.IsError {
				return text, ""
			}
			if strings.Contains(text, "hunter2") {
				t.Error("internal error leaked")
			}
			var e gest.Error
			if err := json.Unmarshal([]byte(text), &e); err != nil {
				t.Errorf("error text %q: %v", text, err)
			}
			return "", e.Code
		},
	})
}

type tools struct{ gest.Controller }
type sum struct {
	Total int `json:"total"`
}

func (*tools) Add() gest.Route {
	return gestmcp.Tool("add", "Adds", func(_ context.Context, in struct {
		A int `json:"a"`
		B int `json:"b"`
	}) (sum, error) {
		return sum{in.A + in.B}, nil
	}, mcp.WithReadOnlyHintAnnotation(true))
}

func TestStdioServesAndQuitsWhenClientLeaves(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	app := gest.New(gest.NewModule("m", gest.Imports(gestmcp.Module(gestmcp.Config{Name: "t", Version: "1", Stdin: inR, Stdout: outW})),
		gest.Controllers(func() *tools { return &tools{} })), quiet)
	ran := make(chan error, 1)
	go func() { ran <- app.Run() }()
	dec := json.NewDecoder(outR)
	ask := func(s string) string {
		go fmt.Fprintln(inW, s)
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	ask(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	if got := ask(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`); !strings.Contains(got, `"a":{"type":"integer"`) || !strings.Contains(got, `"readOnlyHint":true`) {
		t.Errorf("tools = %s", got)
	}
	if got := ask(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"add","arguments":{"a":2,"b":3}}}`); !strings.Contains(got, `"structuredContent":{"total":5}`) {
		t.Errorf("call = %s", got)
	}
	inW.Close()
	select {
	case err := <-ran:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("application kept running after the client left")
	}
}

func TestBadSchemaTagStopsTheApplication(t *testing.T) {
	type bad struct {
		Name string `json:"name" jsonschema:"required,description=x"`
	}
	s, err := gestmcp.New(gestmcp.Config{})
	if err != nil {
		t.Fatal(err)
	}
	r := gestmcp.Tool("t", "T", func(context.Context, bad) (string, error) { return "", nil })
	if err := s.Mount(nil, []*gest.Route{&r}); err == nil || !strings.Contains(err.Error(), "input schema") {
		t.Errorf("err = %v", err)
	}
}
