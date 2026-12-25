// Command shop is one service reached over HTTP, GraphQL, WebSocket, MCP, internal
// events and a schedule. All of them share the same guard and services.
package main

import (
	"flag"
	"log/slog"
	"net/http"

	"shop/orders"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/extension/echo"
	"github.com/gestgo/gest/package/extension/event"
	"github.com/gestgo/gest/package/extension/graphql"
	"github.com/gestgo/gest/package/extension/mcp"
	"github.com/gestgo/gest/package/extension/openapi"
	"github.com/gestgo/gest/package/extension/schedule"
	"github.com/gestgo/gest/package/extension/ws"
	"github.com/gestgo/gest/package/technique/health"
)

// Ports are the ports to listen on. 0 picks a free one.
type Ports struct{ HTTP, WS, MCP int }

// AppModule assembles the application.
func AppModule(p Ports) *gest.Module {
	return gest.NewModule("app", gest.Imports(
		orders.Module,
		health.Module(func(s *orders.Service) []health.Indicator { return []health.Indicator{s} }, orders.Module),
		// GraphQL shares the port of the HTTP API.
		graphql.Module(graphql.Config{NoListen: true}),
		echo.ModuleFrom(func(g *graphql.Server) echo.Config {
			return echo.Config{Port: p.HTTP, Handlers: map[string]http.Handler{"/graphql": g}}
		}),
		ws.Module(ws.Config{Port: p.WS, Authenticate: orders.AuthenticateRequest}),
		mcp.Module(mcp.Config{Name: "shop", Version: "0.1.0", Transport: mcp.HTTP, Port: p.MCP}),
		openapi.Module(openapi.Config{Title: "shop", Version: "0.1.0", Security: map[string]openapi.SecurityScheme{"token": openapi.Bearer()}}),
		event.Module(event.Config{}),
		schedule.Module(schedule.Config{}),
	))
}

func main() {
	var p Ports
	flag.IntVar(&p.HTTP, "http", 8080, "HTTP port")
	flag.IntVar(&p.WS, "ws", 8081, "WebSocket port")
	flag.IntVar(&p.MCP, "mcp", 8082, "MCP port")
	flag.Parse()
	gest.New(AppModule(p),
		gest.WithGlobal(gest.LoggingInterceptor(slog.Default()))).MustRun()
}
