package queue_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/gesttest"
	"github.com/gestgo/gest/package/extension/queue"
)

var quiet = gest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))

type nameDTO struct {
	Name string `json:"name" validate:"required"`
}

func TestConformance(t *testing.T) {
	redis := asynq.RedisClientOpt{Addr: miniredis.RunT(t).Addr()}
	client := queue.NewClient(redis)
	defer client.Close()
	gesttest.TestTransport(t, gesttest.Conformance{
		OneWay:  true,
		Modules: []*gest.Module{queue.Module(queue.Config{Redis: redis})},
		Route: func(h func(context.Context, string) (string, error)) gest.Route {
			return queue.Process("hello", func(ctx context.Context, in nameDTO) error { _, err := h(ctx, in.Name); return err })
		},
		Call: func(t testing.TB, role, name string) (string, gest.Code) {
			if _, err := client.Enqueue(context.Background(), "hello", nameDTO{name}, queue.Header("x-role", role), queue.MaxRetry(0)); err != nil {
				t.Error(err)
			}
			return "", ""
		},
	})
}

type worker struct {
	gest.Controller
	fn func(nameDTO) error
}

func (w *worker) Run() gest.Route {
	return queue.Process("job", func(_ context.Context, in nameDTO) error { return w.fn(in) })
}

func TestRetryArchiveAndUnique(t *testing.T) {
	redis := asynq.RedisClientOpt{Addr: miniredis.RunT(t).Addr()}
	var flaky, bad atomic.Int32
	var client *queue.Client
	w := &worker{fn: func(in nameDTO) error {
		if in.Name == "bad" {
			bad.Add(1)
			return gest.NotFound("gone")
		}
		if flaky.Add(1) < 3 {
			return gest.Unavailable("later")
		}
		return nil
	}}
	gesttest.Start(t, gest.NewModule("m",
		gest.Imports(queue.Module(queue.Config{Redis: redis, PollInterval: 50 * time.Millisecond, RetryDelay: func(int) time.Duration { return time.Millisecond }})),
		gest.Controllers(func(c *queue.Client) *worker { client = c; return w })), quiet)
	ctx := context.Background()
	for _, n := range []string{"flaky", "bad"} {
		if _, err := client.Enqueue(ctx, "job", nameDTO{n}); err != nil {
			t.Fatal(err)
		}
	}
	insp := asynq.NewInspector(redis)
	defer insp.Close()
	gesttest.Eventually(t, "the bad job to be archived", func() bool { l, _ := insp.ListArchivedTasks("default"); return len(l) == 1 })
	gesttest.Eventually(t, "the flaky job to succeed", func() bool { return flaky.Load() == 3 })
	if bad.Load() != 1 {
		t.Errorf("bad job ran %d times", bad.Load())
	}
	opts := []queue.EnqueueOption{queue.ID("one"), queue.Delay(time.Hour)}
	if _, err := client.Enqueue(ctx, "job", nameDTO{"x"}, opts...); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Enqueue(ctx, "job", nameDTO{"x"}, opts...); gest.AsError(err).Code != gest.CodeConflict {
		t.Errorf("err = %v", err)
	}
}

func TestUnreachableRedisFailsStart(t *testing.T) {
	app := gest.New(gest.NewModule("m", gest.Imports(queue.Module(queue.Config{Redis: asynq.RedisClientOpt{Addr: "127.0.0.1:1"}})),
		gest.Controllers(func() *worker { return &worker{} })), quiet)
	if err := app.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "queue: redis") {
		t.Errorf("err = %v", err)
	}
}
