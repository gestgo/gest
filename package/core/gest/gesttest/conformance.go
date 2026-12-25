package gesttest

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/gestgo/gest/package/core/gest"
)

// Conformance describes a transport under test. Every transport must pass
// TestTransport, which is what makes guards and filters portable.
type Conformance struct {
	// Modules supplies the transport.
	Modules []*gest.Module
	// Route declares a route that passes the caller's name to handle. An empty
	// name must be rejected with gest.CodeBadInput, by validation or a pipe.
	Route func(handle func(ctx context.Context, name string) (string, error)) gest.Route
	// Call invokes the route with the header "x-role" set to role. It returns
	// the reply and the error code the client saw. Transports without replies
	// set OneWay and return only delivery errors.
	Call   func(t testing.TB, role, name string) (string, gest.Code)
	OneWay bool
}

type conformanceController struct {
	gest.Controller
	route gest.Route
}

func (c *conformanceController) Handle() gest.Route { return c.route }

type outcome struct {
	name string
	code gest.Code
}

// TestTransport checks guards, validation, error mapping, panics and graceful
// shutdown.
func TestTransport(t *testing.T, c Conformance) {
	t.Helper()
	var mu sync.Mutex
	var outcomes []outcome
	current := ""
	started, release := make(chan struct{}, 16), make(chan struct{})

	route := c.Route(func(ctx context.Context, name string) (string, error) {
		switch name {
		case "missing":
			return "", gest.NotFound("no such name")
		case "secret":
			return "", errors.New("password=hunter2")
		case "panic":
			panic("boom")
		case "slow":
			started <- struct{}{}
			<-release
		}
		if _, ok := gest.FromContext(ctx); !ok {
			return "", errors.New("handler context is not an ExecutionContext")
		}
		return "hello " + name, nil
	}).Guards(gest.GuardFunc(func(ec *gest.ExecutionContext) (bool, error) {
		return ec.Header("x-role") == "admin", nil
	}))
	record := gest.InterceptorFunc(func(_ *gest.ExecutionContext, next gest.Next) (any, error) {
		out, err := next()
		if err == nil {
			mu.Lock()
			outcomes = append(outcomes, outcome{name: current})
			mu.Unlock()
		}
		return out, err
	})
	observe := gest.FilterFunc(func(_ *gest.ExecutionContext, err error) (any, error) {
		mu.Lock()
		outcomes = append(outcomes, outcome{name: current, code: gest.AsError(err).Code})
		mu.Unlock()
		return nil, err
	})

	app := gest.New(gest.NewModule("conformance",
		gest.Imports(c.Modules...),
		gest.Controllers(func() *conformanceController { return &conformanceController{route: route} }),
	), gest.WithGlobal(record, observe), gest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err := app.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}

	for _, tc := range []struct {
		label, role, name string
		want              gest.Code
	}{
		{"success", "admin", "An", ""},
		{"guard rejects", "guest", "An", gest.CodeForbidden},
		{"invalid input", "admin", "", gest.CodeBadInput},
		{"handler error", "admin", "missing", gest.CodeNotFound},
		{"unknown error is hidden", "admin", "secret", gest.CodeInternal},
		{"panic", "admin", "panic", gest.CodeInternal},
	} {
		ok := t.Run(tc.label, func(t *testing.T) {
			mu.Lock()
			outcomes, current = nil, tc.name
			mu.Unlock()
			reply, code := c.Call(t, tc.role, tc.name)
			if !c.OneWay {
				if code != tc.want {
					t.Errorf("caller saw code %q, want %q", code, tc.want)
				}
				if tc.want == "" && reply != "hello "+tc.name {
					t.Errorf("reply = %q", reply)
				}
			}
			Eventually(t, "the handler outcome", func() bool { mu.Lock(); defer mu.Unlock(); return len(outcomes) > 0 })
			mu.Lock()
			defer mu.Unlock()
			if outcomes[0].code != tc.want {
				t.Errorf("pipeline produced code %q, want %q", outcomes[0].code, tc.want)
			}
		})
		if !ok {
			break
		}
	}

	t.Run("stop waits for running handlers", func(t *testing.T) {
		mu.Lock()
		outcomes, current = nil, "slow"
		mu.Unlock()
		called := make(chan string, 1)
		go func() {
			reply, code := c.Call(t, "admin", "slow")
			called <- reply + string(code)
		}()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("handler did not start")
		}
		stopped := make(chan error, 1)
		go func() { stopped <- app.Stop(context.Background()) }()
		select {
		case err := <-stopped:
			t.Errorf("stopped while a handler was running (err=%v)", err)
			stopped <- err
		case <-time.After(150 * time.Millisecond):
		}
		close(release)
		if err := <-stopped; err != nil {
			t.Errorf("stop: %v", err)
		}
		if got := <-called; !c.OneWay && got != "hello slow" {
			t.Errorf("reply during shutdown = %q", got)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(outcomes) != 1 || outcomes[0].code != "" {
			t.Errorf("outcomes = %v, want one success", outcomes)
		}
	})
}
