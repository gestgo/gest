package ws_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/gesttest"
	"github.com/gestgo/gest/package/extension/ws"
)

var quiet = gest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))

type nameDTO struct {
	Name string `json:"name" validate:"required"`
}

func dial(t testing.TB, s *ws.Server, h http.Header) *websocket.Conn {
	t.Helper()
	c, _, err := websocket.Dial(context.Background(), fmt.Sprintf("ws://%s/ws", s.Addr()), &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		t.Fatal(err)
	}
	return c
}
func send(t testing.TB, c *websocket.Conn, s string) {
	t.Helper()
	if err := c.Write(context.Background(), websocket.MessageText, []byte(s)); err != nil {
		t.Error(err)
	}
}
func read(t testing.TB, c *websocket.Conn) (m ws.Message) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, b, err := c.Read(ctx)
	if err != nil {
		t.Error(err)
		return
	}
	_ = json.Unmarshal(b, &m)
	return m
}

func TestConformance(t *testing.T) {
	s := ws.New(ws.Config{Host: "127.0.0.1"})
	gesttest.TestTransport(t, gesttest.Conformance{
		Modules: []*gest.Module{gest.NewModule("ws", gest.Transports(func() *ws.Server { return s }))},
		Route: func(h func(context.Context, string) (string, error)) gest.Route {
			return ws.On("hello", func(ctx context.Context, in nameDTO) (string, error) { return h(ctx, in.Name) })
		},
		Call: func(t testing.TB, role, name string) (string, gest.Code) {
			c := dial(t, s, http.Header{"X-Role": {role}})
			defer c.CloseNow()
			send(t, c, fmt.Sprintf(`{"id":7,"event":"hello","data":{"name":%q}}`, name))
			m := read(t, c)
			if string(m.ID) != "7" {
				t.Errorf("id = %s", m.ID)
			}
			if m.Error != nil {
				return "", m.Error.Code
			}
			var reply string
			_ = json.Unmarshal(m.Data, &reply)
			return reply, ""
		},
	})
}

type chat struct {
	gest.Controller
	s *ws.Server
}

func (c *chat) Join() gest.Route {
	return ws.On("join", func(ctx context.Context, room string) (string, error) {
		k, _ := ws.SocketFrom(ctx)
		k.Join(room)
		who, _ := gest.PrincipalFrom[string](ctx)
		return who, nil
	})
}
func (c *chat) Say() gest.Route {
	return ws.On("say", func(_ context.Context, room string) (gest.Empty, error) {
		return gest.Empty{}, c.s.ToRoom(room, "said", "hi "+room)
	})
}

func TestRoomsAuthAndBadMessages(t *testing.T) {
	var s *ws.Server
	gesttest.Start(t, gest.NewModule("m", gest.Imports(ws.Module(ws.Config{Host: "127.0.0.1", Authenticate: func(r *http.Request) (any, error) {
		if r.Header.Get("Authorization") == "" {
			return nil, errors.New("no token")
		}
		return r.Header.Get("Authorization"), nil
	}})), gest.Controllers(func(srv *ws.Server) *chat { s = srv; return &chat{s: srv} })), quiet)

	url := "http://" + s.Addr().String() + "/ws"
	if res, err := http.Get(url); err != nil || res.StatusCode != 401 {
		t.Errorf("unauthenticated: %v %v", res, err)
	}
	_, res, err := websocket.Dial(context.Background(), url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"x"}, "Origin": {"https://evil.example"}}})
	if err == nil || res.StatusCode != 403 {
		t.Errorf("foreign origin accepted: %v", err)
	}

	a, b := dial(t, s, http.Header{"Authorization": {"an"}}), dial(t, s, http.Header{"Authorization": {"binh"}})
	defer a.CloseNow()
	defer b.CloseNow()
	send(t, a, `{"id":1,"event":"join","data":"r1"}`)
	if m := read(t, a); string(m.Data) != `"an"` {
		t.Errorf("join = %+v", m)
	}
	send(t, b, `{"id":1,"event":"join","data":"r2"}`)
	read(t, b)
	send(t, b, `{"id":2,"event":"say","data":"r1"}`)
	if m := read(t, a); m.Event != "said" || string(m.Data) != `"hi r1"` || m.ID != nil {
		t.Errorf("push = %+v", m)
	}
	if m := read(t, b); string(m.ID) != "2" { // b is not in r1, so this is the reply
		t.Errorf("reply = %+v", m)
	}
	send(t, b, `not json`)
	if m := read(t, b); m.Error == nil || m.Error.Code != gest.CodeBadInput {
		t.Errorf("bad json = %+v", m)
	}
	send(t, b, `{"event":"nope"}`)
	if m := read(t, b); m.Error == nil || m.Error.Code != gest.CodeNotFound {
		t.Errorf("unknown = %+v", m)
	}
	send(t, b, `{"event":"`+strings.Repeat("x", 40<<10)+`"}`)
	if _, _, err := b.Read(context.Background()); websocket.CloseStatus(err) != websocket.StatusMessageTooBig {
		t.Errorf("oversized: %v", err)
	}
}
