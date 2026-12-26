// Package msgtest checks that a msg.Driver keeps the promises of the msg
// package. Every driver runs it against a real or embedded broker.
package msgtest

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/gesttest"
	"github.com/gestgo/gest/package/extension/msg"
)

// Suite describes the driver under test.
type Suite struct {
	// New returns an unconnected driver. Drivers from one Suite must reach the
	// same broker. The subjects are those the test is about to use, for
	// drivers that must create streams or topics.
	New func(t testing.TB, subjects ...string) msg.Driver
	// SkipRedelivery is set for drivers that do not outlive the process.
	SkipRedelivery bool
}

var quiet = gest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
var counter atomic.Int64

func subject(name string) string {
	return fmt.Sprintf("test.%s.%d-%d", name, time.Now().UnixNano(), counter.Add(1))
}

type payload struct {
	Name string `json:"name" validate:"required"`
}

func client(t testing.TB, d msg.Driver) *msg.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := d.Connect(ctx, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close(context.Background()) })
	return msg.NewClient(d, 5*time.Second)
}

type routes struct {
	gest.Controller
	a, b gest.Route
}

func (r *routes) A() gest.Route { return r.a }
func (r *routes) B() gest.Route { return r.b }

type one struct {
	gest.Controller
	r gest.Route
}

func (o *one) Handle() gest.Route { return o.r }

func app(service string, d msg.Driver, c any) *gest.App {
	return gest.New(gest.NewModule("m", gest.Imports(msg.Module(msg.Config{Service: service, Driver: d})), gest.Controllers(c)), quiet)
}

func start(t *testing.T, a *gest.App) {
	t.Helper()
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
}

// Run runs every check the driver's capabilities allow, in parallel.
func (s Suite) Run(t *testing.T) {
	can := s.New(t).Capabilities()
	if can.Requests {
		t.Run("requests conform", func(t *testing.T) { t.Parallel(); s.requests(t) })
		t.Run("request without server or in time", func(t *testing.T) { t.Parallel(); s.failedRequests(t) })
	}
	if can.EphemeralEvents {
		t.Run("ephemeral events conform", func(t *testing.T) { t.Parallel(); s.events(t, true) })
	}
	if !can.DurableEvents {
		return
	}
	t.Run("events conform", func(t *testing.T) { t.Parallel(); s.events(t, false) })
	t.Run("retry then succeed, and dead letters", func(t *testing.T) { t.Parallel(); s.retries(t) })
	t.Run("groups", func(t *testing.T) { t.Parallel(); s.groups(t) })
	if !s.SkipRedelivery {
		t.Run("events survive downtime and crashes", func(t *testing.T) { t.Parallel(); s.redelivery(t) })
	}
}

func (s Suite) requests(t *testing.T) {
	sub := subject("req")
	d := s.New(t, sub)
	var c *msg.Client
	if _, shared := d.(*msg.Memory); shared {
		c = msg.NewClient(d, 0)
	} else {
		c = client(t, s.New(t, sub))
	}
	gesttest.TestTransport(t, gesttest.Conformance{
		Modules: []*gest.Module{msg.Module(msg.Config{Service: "svc", Driver: d})},
		Route: func(h func(context.Context, string) (string, error)) gest.Route {
			return msg.Request(sub, func(ctx context.Context, in payload) (string, error) { return h(ctx, in.Name) })
		},
		Call: func(t testing.TB, role, name string) (string, gest.Code) {
			out, err := msg.Send[string](context.Background(), c, sub, payload{name}, msg.Header("X-Role", role))
			if err == nil {
				return out, ""
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Error("internal error leaked")
			}
			return "", gest.AsError(err).Code
		},
	})
}

func (s Suite) failedRequests(t *testing.T) {
	sub, none := subject("slow"), subject("none")
	release := make(chan struct{})
	d := s.New(t, sub)
	start(t, app("svc", d, func() *one {
		return &one{r: msg.Request(sub, func(context.Context, payload) (string, error) { <-release; return "", nil })}
	}))
	defer close(release)
	c := msg.NewClient(d, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := msg.Send[string](ctx, c, sub, payload{"x"}); gest.AsError(err).Code != gest.CodeTimeout {
		t.Errorf("slow handler: %v", err)
	}
	begin := time.Now()
	if _, err := msg.Send[string](context.Background(), c, none, payload{"x"}); gest.AsError(err).Code != gest.CodeUnavailable {
		t.Errorf("no server: %v", err)
	}
	if time.Since(begin) > 3*time.Second {
		t.Error("a missing server was only noticed by timeout")
	}
}

func (s Suite) events(t *testing.T, ephemeral bool) {
	sub := subject("evt")
	d := s.New(t, sub)
	var c *msg.Client
	if _, shared := d.(*msg.Memory); shared {
		c = msg.NewClient(d, 0)
	} else {
		c = client(t, s.New(t, sub))
	}
	opts := []gest.Option{msg.Retry(1)}
	send := []msg.SendOption{}
	if ephemeral {
		opts, send = []gest.Option{msg.Ephemeral()}, append(send, msg.NotStored())
	}
	gesttest.TestTransport(t, gesttest.Conformance{
		OneWay:  true,
		Modules: []*gest.Module{msg.Module(msg.Config{Service: "svc-" + sub, Driver: d})},
		Route: func(h func(context.Context, string) (string, error)) gest.Route {
			return msg.Event(sub, func(ctx context.Context, in payload) error { _, err := h(ctx, in.Name); return err }).With(opts...)
		},
		Call: func(t testing.TB, role, name string) (string, gest.Code) {
			if err := c.Emit(context.Background(), sub, payload{name}, append(send, msg.Header("X-Role", role))...); err != nil {
				t.Error(err)
			}
			return "", ""
		},
	})
}

func (s Suite) retries(t *testing.T) {
	sub := subject("retry")
	dlq := sub + ".dlq"
	var flaky, hopeless, invalid atomic.Int32
	dead := make(chan msg.Delivery, 10)
	d := s.New(t, sub, dlq)
	start(t, app("svc-"+sub, d, func() *routes {
		return &routes{
			a: msg.Event(sub, func(_ context.Context, in payload) error {
				switch in.Name {
				case "flaky":
					if flaky.Add(1) < 3 {
						return gest.Unavailable("later")
					}
					return nil
				case "hopeless":
					hopeless.Add(1)
					return gest.Unavailable("never")
				default:
					invalid.Add(1)
					return gest.NotFound("no\nsuch thing")
				}
			}).With(msg.Retry(3), msg.Backoff(20*time.Millisecond, 40*time.Millisecond), msg.DeadLetter(dlq)),
			b: msg.Event(dlq, func(ctx context.Context, _ payload) error {
				ec, _ := gest.FromContext(ctx)
				dead <- ec.Raw().(msg.Delivery)
				return nil
			}),
		}
	}))
	c := msg.NewClient(d, 0)
	for _, n := range []string{"flaky", "hopeless", "invalid"} {
		if err := c.Emit(context.Background(), sub, payload{n}, msg.ID(n+sub), msg.Header("traceparent", "00-x")); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]msg.Delivery{}
	for len(got) < 2 {
		select {
		case m := <-dead:
			got[strings.TrimSuffix(m.Headers["gest-original-id"], sub)] = m
		case <-time.After(15 * time.Second):
			t.Fatalf("dead letters = %v", got)
		}
	}
	gesttest.Eventually(t, "the flaky event to succeed", func() bool { return flaky.Load() == 3 })
	if hopeless.Load() != 3 || invalid.Load() != 1 {
		t.Errorf("hopeless ran %d times, invalid %d", hopeless.Load(), invalid.Load())
	}
	h := got["hopeless"].Headers
	if h["gest-attempts"] != "3" || h["gest-error-code"] != "unavailable" || h["gest-original-subject"] != sub || h["traceparent"] != "00-x" {
		t.Errorf("headers = %v", h)
	}
	if got["invalid"].Headers["gest-attempts"] != "1" || string(got["invalid"].Data) != `{"name":"invalid"}` {
		t.Errorf("invalid = %+v", got["invalid"])
	}
}

func (s Suite) groups(t *testing.T) {
	sub := subject("groups")
	const n = 20
	var mail, audit atomic.Int32
	ctor := func() *routes {
		return &routes{
			a: msg.Event(sub, func(context.Context, payload) error { mail.Add(1); return nil }).With(msg.Group("mail-" + sub)),
			b: msg.Event(sub, func(context.Context, payload) error { audit.Add(1); return nil }).With(msg.Group("audit-" + sub)),
		}
	}
	d := s.New(t, sub)
	start(t, app("svc", d, ctor))
	if _, shared := d.(*msg.Memory); !shared {
		start(t, app("svc", s.New(t, sub), ctor)) // a second instance shares the work
	}
	c := msg.NewClient(d, 0)
	for i := range n {
		if err := c.Emit(context.Background(), sub, payload{fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	// Kafka waits several seconds for a new group to gather its members.
	for deadline := time.Now().Add(20 * time.Second); mail.Load() < n || audit.Load() < n; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			break
		}
	}
	time.Sleep(100 * time.Millisecond)
	if mail.Load() != n || audit.Load() != n {
		t.Errorf("mail %d, audit %d, want %d each", mail.Load(), audit.Load(), n)
	}
}

func (s Suite) redelivery(t *testing.T) {
	sub := subject("crash")
	stuck, release := make(chan struct{}, 10), make(chan struct{})
	defer close(release)
	handler := func(fn func(string)) func() *one {
		return func() *one {
			return &one{r: msg.Event(sub, func(_ context.Context, in payload) error { fn(in.Name); return nil }).With(msg.Group("g-" + sub))}
		}
	}
	// The first process dies while handling: its connection closes without an
	// acknowledgement.
	crashing := s.New(t, sub)
	first := app("svc", crashing, handler(func(string) { stuck <- struct{}{}; <-release }))
	if err := first.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	c := client(t, s.New(t, sub))
	if err := c.Emit(context.Background(), sub, payload{"in flight"}); err != nil {
		t.Fatal(err)
	}
	<-stuck
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	_ = crashing.Close(expired)

	if err := c.Emit(context.Background(), sub, payload{"while down"}); err != nil {
		t.Fatal(err)
	}
	seen := make(chan string, 10)
	start(t, app("svc", s.New(t, sub), handler(func(n string) { seen <- n })))
	got := map[string]bool{}
	for len(got) < 2 {
		select {
		case n := <-seen:
			got[n] = true
		case <-time.After(20 * time.Second):
			t.Fatalf("redelivered only %v", got)
		}
	}
}
