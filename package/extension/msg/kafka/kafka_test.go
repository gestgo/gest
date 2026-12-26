package kafka_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kfake"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/gesttest"
	"github.com/gestgo/gest/package/extension/msg"
	"github.com/gestgo/gest/package/extension/msg/kafka"
	"github.com/gestgo/gest/package/extension/msg/msgtest"
)

// brokers returns the servers of GEST_KAFKA_BROKERS, or of a fake cluster.
func brokers(t *testing.T) []string {
	t.Helper()
	if s := os.Getenv("GEST_KAFKA_BROKERS"); s != "" {
		return strings.Split(s, ",")
	}
	c, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SleepOutOfOrder())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c.ListenAddrs()
}

func driver(addrs []string, topics ...string) *kafka.Driver {
	cfg := kafka.Config{Brokers: addrs}
	for _, s := range topics {
		cfg.Topics = append(cfg.Topics, kafka.Topic{Name: s, Partitions: 3, Replication: 1})
	}
	return kafka.New(cfg)
}

func TestSuite(t *testing.T) {
	addrs := brokers(t)
	msgtest.Suite{New: func(_ testing.TB, subjects ...string) msg.Driver { return driver(addrs, subjects...) }}.Run(t)
}

type ordered struct {
	gest.Controller
	topic string
	mu    sync.Mutex
	seen  []string
}

func (o *ordered) Handle() gest.Route {
	failed := false
	return msg.Event(o.topic, func(_ context.Context, s string) error {
		o.mu.Lock()
		defer o.mu.Unlock()
		if s == "3" && !failed {
			failed = true
			return gest.Unavailable("once")
		}
		o.seen = append(o.seen, s)
		return nil
	}).With(msg.Backoff(time.Millisecond, time.Millisecond))
}

func TestKeyKeepsOrderAcrossRetries(t *testing.T) {
	o := &ordered{topic: fmt.Sprintf("orders-%d", time.Now().UnixNano())}
	d := driver(brokers(t), o.topic)
	var c *msg.Client
	gesttest.Start(t, gest.NewModule("m", gest.Imports(msg.Module(msg.Config{Service: o.topic, Driver: d})),
		gest.Controllers(func(client *msg.Client) *ordered { c = client; return o })))
	want := ""
	for i := range 10 {
		want += fmt.Sprint(i)
		if err := c.Emit(context.Background(), o.topic, fmt.Sprint(i), msg.Key("k")); err != nil {
			t.Fatal(err)
		}
	}
	gesttest.Eventually(t, "all events", func() bool { o.mu.Lock(); defer o.mu.Unlock(); return len(o.seen) == 10 })
	if got := strings.Join(o.seen, ""); got != want {
		t.Errorf("order = %s", got)
	}
}

func TestMissingTopicIsReported(t *testing.T) {
	d := driver(brokers(t))
	ctx := context.Background()
	if err := d.Connect(ctx, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	defer d.Close(ctx)
	if err := d.SubscribeEvents(ctx, msg.Subscription{Subject: "nope", Group: "g", Concurrency: 1}, nil); err == nil || !strings.Contains(err.Error(), "Config.Topics") {
		t.Errorf("err = %v", err)
	}
}
