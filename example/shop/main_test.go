package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"shop/orders"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"
	"go.uber.org/fx"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/gesttest"
	"github.com/gestgo/gest/package/extension/echo"
	gestmcp "github.com/gestgo/gest/package/extension/mcp"
	"github.com/gestgo/gest/package/extension/ws"
)

// Without a network: call routes directly.
func TestUnit(t *testing.T) {
	app := gesttest.New(t, AppModule(Ports{}))
	auth := gesttest.Header("Authorization", "Bearer an-token")
	o, err := gesttest.Call[orders.Order](app, "Controller.Create", orders.CreateDTO{Item: "tea", Amount: 2}, auth)
	if err != nil || o.Buyer != "an" {
		t.Errorf("order = %+v %v", o, err)
	}
	_, err = gesttest.Call[orders.Order](app, "Controller.Create", orders.CreateDTO{Item: "tea", Amount: 0}, auth)
	if gest.AsError(err).Code != gest.CodeBadInput {
		t.Errorf("err = %v", err)
	}
}

// With every transport on real ports.
func TestAllTransports(t *testing.T) {
	var (
		h *echo.Server
		w *ws.Server
		m *gestmcp.Server
	)
	gesttest.Start(t, AppModule(Ports{}), gest.WithFx(fx.Populate(&h, &w, &m)))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	request := func(method, path, token, body string) (int, string) {
		req, _ := http.NewRequestWithContext(ctx, method, fmt.Sprintf("http://%s%s", h.Addr(), path), strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}

	url := fmt.Sprintf("ws://%s/ws", w.Addr())
	if _, res, err := websocket.Dial(ctx, url, nil); err == nil || res.StatusCode != 401 {
		t.Errorf("anonymous socket: %v", err)
	}
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer binh-token"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()

	// HTTP, and the event it causes on the socket.
	for _, tc := range []struct {
		method, path, token, body string
		status                    int
	}{
		{"POST", "/orders", "an-token", `{"item":"tea","amount":2}`, 201},
		{"POST", "/orders", "wrong", `{"item":"tea","amount":2}`, 401},
		{"POST", "/orders", "an-token", `{"item":"","amount":2}`, 400},
		{"GET", "/orders/1", "an-token", "", 200},
		{"GET", "/orders/1", "binh-token", "", 404},
		{"GET", "/health/ready", "", "", 200},
		{"GET", "/openapi.json", "", "", 200},
	} {
		if status, body := request(tc.method, tc.path, tc.token, tc.body); status != tc.status {
			t.Errorf("%s %s = %d %s, want %d", tc.method, tc.path, status, body, tc.status)
		}
	}
	for query, want := range map[string]string{
		`{"query":"{orders{item amount}}"}`:                          `{"data":{"orders":[{"amount":2,"item":"tea"}]}}`,
		`{"query":"mutation{createOrder(item:\"x\",amount:0){id}}"}`: `"code":"bad_input"`,
	} {
		if status, body := request("POST", "/graphql", "an-token", query); status != 200 || !strings.Contains(body, want) {
			t.Errorf("%s = %d %s", query, status, body)
		}
	}
	var msg struct {
		Event string
		Data  json.RawMessage
	}
	if err := wsjson.Read(ctx, conn, &msg); err != nil || msg.Event != "sold" || !strings.Contains(string(msg.Data), "tea") {
		t.Errorf("message = %s %s %v", msg.Event, msg.Data, err)
	}

	// WebSocket.
	if err := wsjson.Write(ctx, conn, map[string]any{"event": "orders.create", "data": orders.CreateDTO{Item: "cake", Amount: 1}}); err != nil {
		t.Fatal(err)
	}
	got := ""
	for range 2 { // the reply and the broadcast come in either order
		if err := wsjson.Read(ctx, conn, &msg); err != nil {
			t.Fatal(err)
		}
		got += string(msg.Data)
	}
	if !strings.Contains(got, `"buyer":"binh"`) {
		t.Errorf("messages = %s", got)
	}

	// MCP.
	for token, wantError := range map[string]bool{"an-token": false, "wrong": true} {
		c, err := client.NewStreamableHttpClient(fmt.Sprintf("http://%s/mcp", m.Addr()), transport.WithHTTPHeaders(map[string]string{"Authorization": "Bearer " + token}))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		init := mcp.InitializeRequest{}
		init.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
		init.Params.ClientInfo = mcp.Implementation{Name: "test", Version: "1"}
		if _, err := c.Initialize(ctx, init); err != nil {
			t.Fatal(err)
		}
		call := mcp.CallToolRequest{}
		call.Params.Name = "create_order"
		call.Params.Arguments = orders.CreateDTO{Item: "pen", Amount: 3}
		if res, err := c.CallTool(ctx, call); err != nil || res.IsError != wantError {
			t.Errorf("%s: %+v %v", token, res, err)
		}
	}
}
