// Package event delivers events between handlers of one process.
//
// Events live in memory: they are lost if the process dies. Use a broker (the
// msg package) or a job queue for work that must not be lost.
package event

import (
	"context"
	"fmt"
	"reflect"
	"sync"

	"github.com/gestgo/gest/package/core/gest"
)

// On declares a handler for a named event.
func On[In any](name string, fn func(context.Context, In) error) gest.Route {
	return gest.NewRoute(gest.KindLocal, "", name, func(ctx context.Context, in In) (gest.Empty, error) {
		return gest.Empty{}, fn(ctx, in)
	})
}

// Config configures the bus.
type Config struct {
	// Concurrency bounds handlers running at once. The default is 64.
	Concurrency int
	// MaxPending bounds undelivered events; Emit fails beyond it. The default
	// is 10000.
	MaxPending int
}

// Module delivers events and exports *Bus.
func Module(cfg Config) *gest.Module {
	return gest.NewModule("event", gest.Global(),
		gest.Providers(gest.Value(cfg)), gest.Transports(New), gest.Exports[*Bus]())
}

// Bus emits events.
type Bus struct {
	rt      *gest.Runtime
	routes  map[string][]*gest.Route
	pending chan struct{}
	running chan struct{}
	drain   gest.Drainer
	ctx     context.Context
	cancel  context.CancelFunc
	started bool
	mu      sync.RWMutex
}

// New creates the bus. Most applications use Module instead.
func New(cfg Config) *Bus {
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 64
	}
	if cfg.MaxPending <= 0 {
		cfg.MaxPending = 10000
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Bus{pending: make(chan struct{}, cfg.MaxPending), running: make(chan struct{}, cfg.Concurrency), ctx: ctx, cancel: cancel}
}

// Emit queues the event for every handler and returns without waiting. The
// emitter's authenticated principal is passed on. Handler errors are logged by
// the framework and do not reach the emitter.
func (b *Bus) Emit(ctx context.Context, name string, payload any) error {
	b.mu.RLock()
	started := b.started
	b.mu.RUnlock()
	if !started {
		return gest.Unavailable("event bus is not running")
	}
	routes := b.routes[name]
	for _, r := range routes {
		if t := reflect.TypeOf(payload); t == nil || !t.AssignableTo(r.In()) {
			return fmt.Errorf("event %q carries %v but %s expects %s", name, t, r.Name(), r.In())
		}
	}
	var principal any
	header := func(string) string { return "" }
	if ec, ok := gest.FromContext(ctx); ok {
		principal, header = ec.Principal(), ec.Header
	}
	// Reserve room for all handlers first, so an event is never half-delivered.
	for i := range routes {
		select {
		case b.pending <- struct{}{}:
		default:
			for range i {
				<-b.pending
			}
			return gest.Unavailable("too many pending events")
		}
	}
	for i, r := range routes {
		// Handlers that are still running during shutdown may emit.
		if err := b.drain.Continue(); err != nil {
			for range len(routes) - i {
				<-b.pending
			}
			return err
		}
		go b.deliver(context.WithoutCancel(ctx), r, payload, gest.Input{Principal: principal, Header: header, Raw: payload})
	}
	return nil
}

func (b *Bus) deliver(ctx context.Context, r *gest.Route, payload any, in gest.Input) {
	defer b.drain.End()
	b.running <- struct{}{}
	<-b.pending
	defer func() { <-b.running }()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(b.ctx, cancel)()
	in.Decode = func(into any) error {
		dst, src := reflect.ValueOf(into), reflect.ValueOf(payload)
		if src.Type() == dst.Type() { // pointer payload: into is the allocated value
			dst.Elem().Set(src.Elem())
		} else {
			dst.Elem().Set(src)
		}
		return nil
	}
	if _, err := b.rt.Execute(ctx, r, in); err != nil {
		if e := gest.AsError(err); e.Code != gest.CodeInternal { // internal errors are already logged
			b.rt.Logger().WarnContext(ctx, "event rejected", "event", r.Pattern(), "route", r.Name(), "error", e)
		}
	}
}

// Kinds implements gest.Transport.
func (b *Bus) Kinds() []gest.Kind { return []gest.Kind{gest.KindLocal} }

// Internal implements gest.InternalTransport.
func (b *Bus) Internal() {}

// Mount implements gest.Transport.
func (b *Bus) Mount(rt *gest.Runtime, routes []*gest.Route) error {
	b.rt, b.routes = rt, map[string][]*gest.Route{}
	for _, r := range routes {
		b.routes[r.Pattern()] = append(b.routes[r.Pattern()], r)
	}
	return nil
}

// Start implements gest.Transport.
func (b *Bus) Start(context.Context) error {
	b.mu.Lock()
	b.started = true
	b.mu.Unlock()
	return nil
}

// Stop delivers the remaining events, then refuses new ones.
func (b *Bus) Stop(ctx context.Context) error { defer b.cancel(); return b.drain.Drain(ctx) }
