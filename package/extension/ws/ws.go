// Package ws serves gest routes over WebSocket.
//
// Clients send {"id": 1, "event": "chat.send", "data": {...}} and receive
// {"id": 1, "event": "chat.send", "data": ...} or the same with "error".
// Messages pushed by the server have no id.
package ws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/httpserver"
)

// On declares a handler for a client event.
func On[In, Out any](event string, fn func(context.Context, In) (Out, error)) gest.Route {
	return gest.NewRoute(gest.KindWS, "", event, fn)
}

// Config configures the WebSocket server.
type Config struct {
	Host string
	// Port to listen on; 0 picks a free port. It is ignored with NoListen.
	Port int
	// Path accepts connections. The default is "/ws".
	Path string
	// NoListen starts no server. Mount the *Server yourself, for example with
	// echo.Config.Handlers.
	NoListen bool
	// AllowedOrigins lists other hosts whose pages may connect, such as
	// "app.example.com". Same-origin pages and non-browser clients always may.
	AllowedOrigins []string
	// Authenticate runs once per connection, before the upgrade. Its result
	// becomes the principal of every message. An error refuses the connection.
	Authenticate func(r *http.Request) (any, error)
	// ReadLimit bounds one message in bytes. The default is 32 KiB.
	ReadLimit int64
	// WriteTimeout closes clients that do not read. The default is 10 seconds.
	WriteTimeout time.Duration
}

// Module serves the application's WebSocket routes and exports *Server.
func Module(cfg Config) *gest.Module { return ModuleFrom(gest.Value(cfg)) }

// ModuleFrom is Module with a Config built from injected dependencies.
func ModuleFrom(ctor any, imports ...*gest.Module) *gest.Module {
	return gest.NewModule("ws", gest.Global(), gest.Imports(imports...),
		gest.Providers(ctor), gest.Transports(New), gest.Exports[*Server]())
}

// Message is the wire format in both directions.
type Message struct {
	ID    json.RawMessage `json:"id,omitempty"`
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data,omitempty"`
	Error *gest.Error     `json:"error,omitempty"`
}

// Server is the WebSocket transport.
type Server struct {
	cfg    Config
	rt     *gest.Runtime
	routes map[string]*gest.Route
	http   httpserver.Server
	drain  gest.Drainer
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.RWMutex
	sockets map[*Socket]struct{}
	rooms   map[string]map[*Socket]struct{}
	closing bool
}

// New creates the transport. Most applications use Module instead.
func New(cfg Config) *Server {
	if cfg.Path == "" {
		cfg.Path = "/ws"
	}
	if cfg.ReadLimit <= 0 {
		cfg.ReadLimit = 32 << 10
	}
	if cfg.WriteTimeout <= 0 {
		cfg.WriteTimeout = 10 * time.Second
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Server{cfg: cfg, ctx: ctx, cancel: cancel, sockets: map[*Socket]struct{}{}, rooms: map[string]map[*Socket]struct{}{}}
}

// Socket is one client connection.
type Socket struct {
	s         *Server
	conn      *websocket.Conn
	principal any
	rooms     map[string]struct{} // guarded by s.mu
}

// SocketFrom returns the connection that sent the message being handled.
func SocketFrom(ctx context.Context) (*Socket, bool) {
	ec, ok := gest.FromContext(ctx)
	if !ok {
		return nil, false
	}
	k, ok := ec.Raw().(*Socket)
	return k, ok
}

// Principal returns what Config.Authenticate returned.
func (k *Socket) Principal() any { return k.principal }

// Emit sends an event to this client.
func (k *Socket) Emit(event string, data any) error {
	b, err := encode(event, data)
	if err != nil {
		return err
	}
	return k.write(b)
}

func (k *Socket) write(b []byte) error {
	ctx, cancel := context.WithTimeout(k.s.ctx, k.s.cfg.WriteTimeout)
	defer cancel()
	return k.conn.Write(ctx, websocket.MessageText, b)
}

// Join adds the client to a room. Rooms are local to this process.
func (k *Socket) Join(room string) {
	k.s.mu.Lock()
	defer k.s.mu.Unlock()
	if _, open := k.s.sockets[k]; !open {
		return
	}
	if k.s.rooms[room] == nil {
		k.s.rooms[room] = map[*Socket]struct{}{}
	}
	k.s.rooms[room][k] = struct{}{}
	k.rooms[room] = struct{}{}
}

// Leave removes the client from a room.
func (k *Socket) Leave(room string) {
	k.s.mu.Lock()
	defer k.s.mu.Unlock()
	k.leave(room)
}

func (k *Socket) leave(room string) {
	delete(k.rooms, room)
	delete(k.s.rooms[room], k)
	if len(k.s.rooms[room]) == 0 {
		delete(k.s.rooms, room)
	}
}

// Broadcast sends an event to every client.
func (s *Server) Broadcast(event string, data any) error {
	s.mu.RLock()
	targets := keys(s.sockets)
	s.mu.RUnlock()
	return s.send(targets, event, data)
}

// ToRoom sends an event to every client in a room.
func (s *Server) ToRoom(room, event string, data any) error {
	s.mu.RLock()
	targets := keys(s.rooms[room])
	s.mu.RUnlock()
	return s.send(targets, event, data)
}

func keys(m map[*Socket]struct{}) []*Socket {
	out := make([]*Socket, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// send writes concurrently so one slow client does not delay the others. A
// client that cannot be written to is disconnected and is not an error.
func (s *Server) send(targets []*Socket, event string, data any) error {
	b, err := encode(event, data)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	for _, k := range targets {
		wg.Add(1)
		go func() { defer wg.Done(); _ = k.write(b) }()
	}
	wg.Wait()
	return nil
}

func encode(event string, data any) ([]byte, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("ws: encode %s: %w", event, err)
	}
	return json.Marshal(Message{Event: event, Data: raw})
}

// ServeHTTP upgrades the request and serves the connection.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var principal any
	if s.cfg.Authenticate != nil {
		p, err := s.cfg.Authenticate(r)
		if err != nil {
			http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
			return
		}
		principal = p
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: s.cfg.AllowedOrigins})
	if err != nil {
		return // Accept has written the response
	}
	conn.SetReadLimit(s.cfg.ReadLimit)
	k := &Socket{s: s, conn: conn, principal: principal, rooms: map[string]struct{}{}}
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		_ = conn.Close(websocket.StatusGoingAway, "shutting down")
		return
	}
	s.sockets[k] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		for room := range k.rooms {
			k.leave(room)
		}
		delete(s.sockets, k)
		s.mu.Unlock()
		_ = conn.CloseNow()
	}()
	// Messages of one connection are handled in order.
	for {
		_, b, err := conn.Read(s.ctx)
		if err != nil {
			return
		}
		if s.drain.Begin() != nil {
			return
		}
		err = s.handle(r, k, b)
		s.drain.End()
		if err != nil {
			return
		}
	}
}

func (s *Server) handle(r *http.Request, k *Socket, b []byte) error {
	var m Message
	if err := json.Unmarshal(b, &m); err != nil {
		return s.reply(k, Message{Error: gest.BadInput("malformed message")})
	}
	reply := Message{ID: m.ID, Event: m.Event}
	route := s.routes[m.Event]
	if route == nil {
		reply.Error = gest.NotFound("unknown event")
		return s.reply(k, reply)
	}
	out, err := s.rt.Execute(s.ctx, route, gest.Input{
		Header: r.Header.Get, Raw: k, Principal: k.principal,
		Decode: func(into any) error {
			if len(m.Data) == 0 {
				return nil
			}
			return json.Unmarshal(m.Data, into)
		},
	})
	if err != nil {
		reply.Error = gest.AsError(err)
	} else if _, empty := out.(gest.Empty); !empty {
		if reply.Data, err = json.Marshal(out); err != nil {
			s.rt.Logger().Error("encode reply", "route", route.Name(), "error", err)
			reply.Error = gest.NewError(gest.CodeInternal, "internal error")
		}
	}
	return s.reply(k, reply)
}

func (s *Server) reply(k *Socket, m Message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return k.write(b)
}

// Addr returns the bound address, or nil when not listening.
func (s *Server) Addr() net.Addr { return s.http.Addr() }

// Kinds implements gest.Transport.
func (s *Server) Kinds() []gest.Kind { return []gest.Kind{gest.KindWS} }

// Mount implements gest.Transport.
func (s *Server) Mount(rt *gest.Runtime, routes []*gest.Route) error {
	s.rt, s.routes = rt, map[string]*gest.Route{}
	for _, r := range routes {
		s.routes[r.Pattern()] = r
	}
	return nil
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

// Stop answers running messages, then closes every connection.
func (s *Server) Stop(ctx context.Context) error {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	err := s.drain.Drain(ctx)
	s.mu.RLock()
	open := keys(s.sockets)
	s.mu.RUnlock()
	var wg sync.WaitGroup
	for _, k := range open {
		wg.Add(1)
		go func() { defer wg.Done(); _ = k.conn.Close(websocket.StatusGoingAway, "shutting down") }()
	}
	closed := make(chan struct{})
	go func() { wg.Wait(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second): // clients that ignore the close frame
	case <-ctx.Done():
	}
	s.cancel()
	return errors.Join(err, s.http.Close())
}
