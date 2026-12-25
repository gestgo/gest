// Package gesttest runs gest modules in tests without opening ports or
// connecting to brokers.
package gesttest

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gestgo/gest/package/core/gest"
)

// App is an application whose routes are called directly.
type App struct {
	*gest.App
	t testing.TB
}

type transport struct{}

func (transport) Kinds() []gest.Kind {
	return []gest.Kind{gest.KindHTTP, gest.KindGRPC, gest.KindRequest, gest.KindEvent, gest.KindLocal,
		gest.KindCron, gest.KindJob, gest.KindMCP, gest.KindWS, gest.KindGraphQL, gest.KindCommand, gest.KindQuery}
}
func (transport) Mount(*gest.Runtime, []*gest.Route) error { return nil }
func (transport) Start(context.Context) error              { return nil }
func (transport) Stop(context.Context) error               { return nil }

// New starts the module with its transports replaced by direct calls, and
// stops it when the test ends. Use gest.WithOverride to replace providers.
func New(t testing.TB, module *gest.Module, opts ...gest.AppOption) *App {
	t.Helper()
	opts = append(opts, gest.WithoutModuleTransports(), gest.WithTransport(transport{}))
	return &App{App: Start(t, module, opts...), t: t}
}

// Start starts the module with its real transports and stops it when the test
// ends.
func Start(t testing.TB, module *gest.Module, opts ...gest.AppOption) *gest.App {
	t.Helper()
	app := gest.New(module, opts...)
	if err := app.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		if err := app.Stop(context.Background()); err != nil {
			t.Errorf("stop: %v", err)
		}
	})
	return app
}

// CallOption configures a call.
type CallOption func(*call)

type call struct {
	headers   map[string]string
	principal any
}

// Header sets a request header.
func Header(name, value string) CallOption {
	return func(c *call) { c.headers[strings.ToLower(name)] = value }
}

// Principal sets the authenticated caller.
func Principal(p any) CallOption { return func(c *call) { c.principal = p } }

// Call runs a route through the full pipeline. name is "Controller.Method".
// in is assigned directly when its type matches, and converted through JSON
// otherwise; pass nil for no input.
func Call[Out any](app *App, name string, in any, opts ...CallOption) (Out, error) {
	app.t.Helper()
	var zero Out
	var route *gest.Route
	for _, r := range app.Routes() {
		if r.Name() == name {
			route = r
		}
	}
	if route == nil {
		app.t.Fatalf("no route named %q", name)
	}
	c := call{headers: map[string]string{}}
	for _, o := range opts {
		o(&c)
	}
	out, err := app.Runtime().Execute(context.Background(), route, gest.Input{
		Header:    func(k string) string { return c.headers[strings.ToLower(k)] },
		Principal: c.principal,
		Decode: func(into any) error {
			if in == nil {
				return nil
			}
			dst, src := reflect.ValueOf(into).Elem(), reflect.ValueOf(in)
			if src.Type().AssignableTo(dst.Type()) {
				dst.Set(src)
				return nil
			}
			b, err := json.Marshal(in)
			if err != nil {
				return err
			}
			return json.Unmarshal(b, into)
		},
	})
	if err != nil {
		return zero, err
	}
	typed, ok := out.(Out)
	if !ok && out != nil {
		app.t.Fatalf("%s returned %T, not %s", name, out, reflect.TypeFor[Out]())
	}
	return typed, nil
}

// Eventually polls cond until it holds or five seconds pass.
func Eventually(t testing.TB, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}
