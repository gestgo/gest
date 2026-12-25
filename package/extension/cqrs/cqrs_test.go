package cqrs_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/gesttest"
	"github.com/gestgo/gest/package/extension/cqrs"
)

var quiet = gest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))

type place struct {
	Item string `validate:"required"`
}
type count struct{}
type orphan struct{}

type handlers struct {
	gest.Controller
	bus   *cqrs.Bus
	items []string
}

func (h *handlers) Place() gest.Route {
	return cqrs.OnCommand(func(ctx context.Context, in place) (string, error) {
		user, _ := gest.PrincipalFrom[string](ctx)
		if in.Item == "none" {
			return "", gest.NotFound("no such item")
		}
		h.items = append(h.items, in.Item)
		return user + " bought " + in.Item, nil
	}).Guards(gest.GuardFunc(func(ec *gest.ExecutionContext) (bool, error) { return ec.Principal() != nil, nil }))
}

func (h *handlers) Count() gest.Route {
	return cqrs.OnQuery(func(context.Context, count) (int, error) { return len(h.items), nil })
}

func (h *handlers) HTTP() gest.Route {
	return gest.Post("/orders", func(ctx context.Context, in place) (string, error) {
		return cqrs.Execute[string](ctx, h.bus, in)
	})
}

func TestBus(t *testing.T) {
	var bus *cqrs.Bus
	app := gesttest.New(t, gest.NewModule("m", gest.Imports(cqrs.Module()),
		gest.Controllers(func(b *cqrs.Bus) *handlers { bus = b; return &handlers{bus: b} })), quiet)
	ctx, an := context.Background(), gesttest.Principal("an")

	if got, err := gesttest.Call[string](app, "handlers.HTTP", place{Item: "tea"}, an); err != nil || got != "an bought tea" {
		t.Errorf("got %q %v", got, err)
	}
	if n, err := cqrs.Ask[int](ctx, bus, count{}); err != nil || n != 1 {
		t.Errorf("count = %d %v", n, err)
	}
	if _, err := cqrs.Execute[string](ctx, bus, place{Item: "tea"}); gest.AsError(err).Code != gest.CodeForbidden {
		t.Errorf("guard = %v", err)
	}
	if _, err := cqrs.Execute[string](ctx, bus, place{}); err == nil {
		t.Error("invalid command accepted")
	}
	if _, err := gesttest.Call[string](app, "handlers.HTTP", place{Item: "none"}, an); gest.AsError(err).Code != gest.CodeNotFound {
		t.Errorf("error code lost: %v", err)
	}
	for want, call := range map[string]func() error{
		"no handler for command":  func() error { _, err := cqrs.Execute[string](ctx, bus, orphan{}); return err },
		"no handler for query":    func() error { _, err := cqrs.Ask[string](ctx, bus, place{}); return err },
		"returns string, not int": func() error { _, err := cqrs.Execute[int](ctx, bus, place{Item: "x"}); return err },
		"nil command":             func() error { _, err := cqrs.Execute[int](ctx, bus, nil); return err },
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
	if n, _ := cqrs.Ask[int](ctx, bus, count{}); n != 1 {
		t.Errorf("a rejected command ran: %d", n)
	}
	if err := app.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := cqrs.Ask[int](ctx, bus, count{}); !errors.Is(err, gest.ErrClosed) {
		t.Errorf("after stop = %v", err)
	}
}

type one struct {
	gest.Controller
	routes []gest.Route
}

func (o *one) A() gest.Route { return o.routes[0] }
func (o *one) B() gest.Route { return o.routes[1] }

func TestMistakesStopTheApplication(t *testing.T) {
	ok := cqrs.OnQuery(func(context.Context, count) (int, error) { return 0, nil })
	for want, second := range map[string]gest.Route{
		"both handle":                 ok,
		"must be a named struct type": cqrs.OnCommand(func(context.Context, string) (int, error) { return 0, nil }),
	} {
		err := gest.New(gest.NewModule("m", gest.Imports(cqrs.Module()), gest.Controllers(func() *one { return &one{routes: []gest.Route{ok, second}} })), quiet).Err()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
}
