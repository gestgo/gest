package msg_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/extension/msg"
	"github.com/gestgo/gest/package/extension/msg/msgtest"
)

func TestMemory(t *testing.T) {
	msgtest.Suite{SkipRedelivery: true, New: func(testing.TB, ...string) msg.Driver { return msg.NewMemory() }}.Run(t)
}

type limited struct {
	*msg.Memory
	can msg.Capabilities
}

func (l limited) Capabilities() msg.Capabilities { return l.can }

type controller struct {
	gest.Controller
	a, b gest.Route
}

func (c *controller) A() gest.Route { return c.a }
func (c *controller) B() gest.Route { return c.b }

func TestRefusedConfigurations(t *testing.T) {
	nop := func(context.Context, gest.Empty) error { return nil }
	req := msg.Request("r", func(context.Context, gest.Empty) (string, error) { return "", nil })
	evt := msg.Event("e", nop)
	all := msg.Capabilities{Requests: true, DurableEvents: true, EphemeralEvents: true, Groups: true}
	for want, tc := range map[string]struct {
		can  msg.Capabilities
		a, b gest.Route
	}{
		"does not support requests":    {msg.Capabilities{DurableEvents: true}, req, evt},
		"add msg.Ephemeral()":          {msg.Capabilities{EphemeralEvents: true}, evt, evt},
		"no consumer groups":           {msg.Capabilities{EphemeralEvents: true}, evt.With(msg.Ephemeral(), msg.Group("g")), evt.With(msg.Ephemeral())},
		"cannot be retried":            {all, evt.With(msg.Ephemeral(), msg.Retry(2)), req},
		"would reach only one of them": {all, evt.With(msg.Group("g")), evt.With(msg.Group("g"))},
		"cannot go back":               {all, evt.With(msg.DeadLetter("e")), req},
	} {
		err := gest.New(gest.NewModule("m",
			gest.Imports(msg.Module(msg.Config{Service: "s", Driver: limited{msg.NewMemory(), tc.can}})),
			gest.Controllers(func() *controller { return &controller{a: tc.a, b: tc.b} })),
			gest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))).Err()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
}
