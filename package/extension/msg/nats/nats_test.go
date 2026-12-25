package nats_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/gestgo/gest/package/extension/msg"
	"github.com/gestgo/gest/package/extension/msg/msgtest"
	gestnats "github.com/gestgo/gest/package/extension/msg/nats"
)

func broker(t *testing.T) string {
	t.Helper()
	s, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: t.TempDir(), NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	go s.Start()
	t.Cleanup(func() { s.Shutdown(); s.WaitForShutdown() })
	if !s.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats did not start")
	}
	return s.ClientURL()
}

func TestSuite(t *testing.T) {
	url := broker(t)
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	// Streams are created here, one at a time: nats-server itself has a data
	// race when the same stream is updated concurrently.
	var mu sync.Mutex
	made := map[string]bool{}
	msgtest.Suite{New: func(t testing.TB, subjects ...string) msg.Driver {
		mu.Lock()
		defer mu.Unlock()
		if len(subjects) > 0 && !made[subjects[0]] && !strings.HasPrefix(subjects[0], "test.req.") && !strings.HasPrefix(subjects[0], "test.slow.") {
			made[subjects[0]] = true
			if _, err := js.CreateStream(context.Background(), jetstream.StreamConfig{Name: strings.ReplaceAll(subjects[0], ".", "_"), Subjects: subjects, Storage: jetstream.MemoryStorage}); err != nil {
				t.Fatal(err)
			}
		}
		return gestnats.New(gestnats.Config{URL: url, AckWait: time.Second})
	}}.Run(t)
}

func TestStreamMistakesAreReported(t *testing.T) {
	d := gestnats.New(gestnats.Config{URL: broker(t), Streams: []jetstream.StreamConfig{{Name: "S", Subjects: []string{"s.>"}}}})
	ctx := context.Background()
	if err := d.Connect(ctx, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	defer d.Close(ctx)
	for want, err := range map[string]error{
		"must not belong to a stream":  d.ServeRequests(ctx, msg.Subscription{Subject: "s.x", Group: "g", Concurrency: 1}, nil),
		"add one to Config.Streams":    d.SubscribeEvents(ctx, msg.Subscription{Subject: "x", Group: "g", Concurrency: 1}, nil),
		"no stream stores dead letter": d.SubscribeEvents(ctx, msg.Subscription{Subject: "s.x", DeadLetter: "x", Group: "g", Concurrency: 1}, nil),
		`no stream stores "x"`:         d.Publish(ctx, msg.Message{Subject: "x"}),
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
}
