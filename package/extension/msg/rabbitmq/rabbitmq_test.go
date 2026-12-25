package rabbitmq

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/gesttest"
	"github.com/gestgo/gest/package/extension/msg"
	"github.com/gestgo/gest/package/extension/msg/msgtest"
)

func url(t testing.TB) string {
	u := os.Getenv("GEST_RABBITMQ_URL")
	if u == "" {
		t.Skip("set GEST_RABBITMQ_URL to run, for example amqp://guest:guest@localhost:5672/")
	}
	return u
}

func TestSuite(t *testing.T) {
	u := url(t)
	msgtest.Suite{New: func(testing.TB, ...string) msg.Driver { return New(Config{URL: u}) }}.Run(t)
}

type controller struct {
	gest.Controller
	n atomic.Int32
}

func (c *controller) Handle() gest.Route {
	return msg.Event("reconnect.test", func(context.Context, string) error { c.n.Add(1); return nil })
}
func (c *controller) Reply() gest.Route {
	return msg.Request("reconnect.request", func(context.Context, string) (string, error) { return "ok", nil })
}

func TestReconnectRestoresConsumers(t *testing.T) {
	d := New(Config{URL: url(t), ReconnectDelay: 50 * time.Millisecond})
	c := &controller{}
	var client *msg.Client
	gesttest.Start(t, gest.NewModule("m", gest.Imports(msg.Module(msg.Config{Service: "reconnect", Driver: d})),
		gest.Controllers(func(m *msg.Client) *controller { client = m; return c })))
	for round := range int32(2) {
		s, err := d.current()
		if err != nil {
			t.Fatal(err)
		}
		if round == 0 {
			_ = s.conn.Close()
		} else {
			_ = s.pub.Close() // a single broken channel must recover too
		}
		gesttest.Eventually(t, "a new session", func() bool { n, err := d.current(); return err == nil && n != s })
		if err := client.Emit(context.Background(), "reconnect.test", "x"); err != nil {
			t.Fatal(err)
		}
		gesttest.Eventually(t, "the event", func() bool { return c.n.Load() > round })
		if out, err := msg.Send[string](context.Background(), client, "reconnect.request", "x"); err != nil || out != "ok" {
			t.Errorf("request after reconnect: %q %v", out, err)
		}
	}
}
