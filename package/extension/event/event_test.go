package event_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/gesttest"
	"github.com/gestgo/gest/package/extension/event"
)

var quiet = gest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))

type named struct {
	Name string `validate:"required"`
	Role string
}

func TestConformance(t *testing.T) {
	bus := event.New(event.Config{})
	gesttest.TestTransport(t, gesttest.Conformance{
		OneWay:  true,
		Modules: []*gest.Module{gest.NewModule("bus", gest.Transports(func() *event.Bus { return bus }))},
		Route: func(h func(context.Context, string) (string, error)) gest.Route {
			return event.On("hello", func(ctx context.Context, in named) error { _, err := h(ctx, in.Name); return err })
		},
		Call: func(t testing.TB, role, name string) (string, gest.Code) {
			// Events inherit headers from the request that emits them.
			ctx := emitter(t, role)
			if err := bus.Emit(ctx, "hello", named{Name: name}); err != nil {
				t.Error(err)
			}
			return "", ""
		},
	})
}

type capture struct {
	gest.Controller
	ctx chan context.Context
}

func (c *capture) Handle() gest.Route {
	return gest.Get("/", func(ctx context.Context, _ gest.Empty) (gest.Empty, error) { c.ctx <- ctx; return gest.Empty{}, nil })
}
func emitter(t testing.TB, role string) context.Context {
	c := &capture{ctx: make(chan context.Context, 1)}
	app := gesttest.New(t, gest.NewModule("emitter", gest.Controllers(func() *capture { return c })), quiet)
	if _, err := gesttest.Call[gest.Empty](app, "capture.Handle", nil, gesttest.Header("x-role", role), gesttest.Principal(role)); err != nil {
		t.Error(err)
	}
	return <-c.ctx
}

type chain struct {
	gest.Controller
	bus    *event.Bus
	seen   atomic.Int32
	who    atomic.Value
	gate   chan struct{}
	inside chan struct{}
}

func (c *chain) First() gest.Route {
	return event.On("first", func(ctx context.Context, in *named) error {
		who, _ := gest.PrincipalFrom[string](ctx)
		c.who.Store(who)
		c.inside <- struct{}{}
		<-c.gate
		return c.bus.Emit(ctx, "second", in.Name)
	})
}
func (c *chain) Second() gest.Route {
	return event.On("second", func(context.Context, string) error { c.seen.Add(1); return nil })
}
func (c *chain) SecondToo() gest.Route {
	return event.On("second", func(context.Context, string) error { c.seen.Add(1); return nil })
}

func TestChainDuringShutdown(t *testing.T) {
	c := &chain{gate: make(chan struct{}), inside: make(chan struct{}, 1)}
	app := gest.New(gest.NewModule("m", gest.Imports(event.Module(event.Config{})),
		gest.Controllers(func(b *event.Bus) *chain { c.bus = b; return c })), quiet)
	if err := c.bus.Emit(context.Background(), "first", &named{}); err == nil {
		t.Error("emit before start must fail")
	}
	if err := app.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := c.bus.Emit(context.Background(), "first", "wrong type"); err == nil || !strings.Contains(err.Error(), "expects *event_test.named") {
		t.Errorf("err = %v", err)
	}
	if err := c.bus.Emit(emitter(t, "an"), "first", &named{Name: "x"}); err != nil {
		t.Fatal(err)
	}
	<-c.inside
	done := make(chan error)
	go func() { done <- app.Stop(context.Background()) }()
	close(c.gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if c.seen.Load() != 2 || c.who.Load() != "an" {
		t.Errorf("seen %d, principal %v", c.seen.Load(), c.who.Load())
	}
	if err := c.bus.Emit(context.Background(), "second", "x"); gest.AsError(err).Code != gest.CodeUnavailable {
		t.Errorf("emit after stop: %v", err)
	}
}

func TestBackpressure(t *testing.T) {
	c := &chain{gate: make(chan struct{}), inside: make(chan struct{}, 8)}
	gesttest.Start(t, gest.NewModule("m", gest.Imports(event.Module(event.Config{Concurrency: 1, MaxPending: 1})),
		gest.Controllers(func(b *event.Bus) *chain { c.bus = b; return c })), quiet)
	if err := c.bus.Emit(context.Background(), "first", &named{Name: "x"}); err != nil {
		t.Fatal(err)
	}
	<-c.inside
	if err := c.bus.Emit(context.Background(), "first", &named{Name: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := c.bus.Emit(context.Background(), "first", &named{Name: "x"}); gest.AsError(err).Code != gest.CodeUnavailable {
		t.Errorf("err = %v", err)
	}
	close(c.gate)
}

type pinger struct {
	gest.Controller
	bus *event.Bus
	got chan string
}

func (c *pinger) Ping() gest.Route {
	return gest.Post("/ping", func(ctx context.Context, _ gest.Empty) (gest.Empty, error) {
		return gest.Empty{}, c.bus.Emit(ctx, "ping", "hi")
	})
}

func (c *pinger) OnPing() gest.Route {
	return event.On("ping", func(_ context.Context, s string) error { c.got <- s; return nil })
}

// The bus needs no network, so it also runs when gesttest replaces transports.
func TestRunsInGesttest(t *testing.T) {
	got := make(chan string, 1)
	app := gesttest.New(t, gest.NewModule("m", gest.Imports(event.Module(event.Config{})),
		gest.Controllers(func(b *event.Bus) *pinger { return &pinger{bus: b, got: got} })))
	if _, err := gesttest.Call[gest.Empty](app, "pinger.Ping", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-got:
		if s != "hi" {
			t.Error(s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("event not delivered")
	}
}
