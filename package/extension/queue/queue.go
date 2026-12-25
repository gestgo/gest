// Package queue processes background jobs stored in Redis, using asynq.
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/hibiken/asynq"
	"go.uber.org/fx"

	"github.com/gestgo/gest/package/core/gest"
)

// Process declares the handler of a job type. Errors that cannot succeed on a
// retry, such as gest.BadInput, archive the job at once; others are retried.
func Process[In any](jobType string, fn func(context.Context, In) error) gest.Route {
	return gest.NewRoute(gest.KindJob, "", jobType, func(ctx context.Context, in In) (gest.Empty, error) {
		return gest.Empty{}, fn(ctx, in)
	})
}

// Config configures the worker and the client.
type Config struct {
	Redis asynq.RedisConnOpt
	// Concurrency bounds jobs running at once in this process. The default is
	// 10.
	Concurrency int
	// Queues maps the queues to work on to their priority. The default is only
	// "default".
	Queues map[string]int
	// RetryDelay returns the wait before the n-th retry. The default is
	// asynq's exponential backoff.
	RetryDelay func(n int) time.Duration
	// PollInterval is how often delayed and retried jobs are checked. The
	// default is 5 seconds.
	PollInterval time.Duration
	// ShutdownTimeout bounds the wait for running jobs; unfinished ones go back
	// to the queue. Keep it below gest.WithStopTimeout. The default is 25s.
	ShutdownTimeout time.Duration
}

// Module processes the application's jobs and exports *Client. An application
// without job routes only enqueues.
func Module(cfg Config) *gest.Module { return ModuleFrom(gest.Value(cfg)) }

// ModuleFrom is Module with a Config built from injected dependencies.
func ModuleFrom(ctor any, imports ...*gest.Module) *gest.Module {
	return gest.NewModule("queue", gest.Global(), gest.Imports(imports...),
		gest.Providers(ctor, newClient), gest.Transports(New), gest.Exports[*Client]())
}

type envelope struct {
	Headers map[string]string `json:"headers,omitempty"`
	Data    json.RawMessage   `json:"data"`
}

// Client enqueues jobs.
type Client struct{ c *asynq.Client }

// NewClient creates a client. Inject the one exported by Module instead when
// running inside an application.
func NewClient(redis asynq.RedisConnOpt) *Client { return &Client{asynq.NewClient(redis)} }

func newClient(lc fx.Lifecycle, cfg Config) (*Client, error) {
	if cfg.Redis == nil {
		return nil, errors.New("queue: Config.Redis is required")
	}
	c := NewClient(cfg.Redis)
	lc.Append(fx.Hook{
		OnStart: func(context.Context) error {
			if err := c.c.Ping(); err != nil {
				return fmt.Errorf("queue: redis: %w", err)
			}
			return nil
		},
		OnStop: func(context.Context) error { return c.Close() },
	})
	return c, nil
}

// Close closes the connection.
func (c *Client) Close() error { return c.c.Close() }

// EnqueueOption configures one job.
type EnqueueOption func(*enqueue)

type enqueue struct {
	opts    []asynq.Option
	headers map[string]string
}

func with(o asynq.Option) EnqueueOption { return func(e *enqueue) { e.opts = append(e.opts, o) } }

// On puts the job on a named queue.
func On(queue string) EnqueueOption { return with(asynq.Queue(queue)) }

// Delay runs the job after d.
func Delay(d time.Duration) EnqueueOption { return with(asynq.ProcessIn(d)) }

// At runs the job at t.
func At(t time.Time) EnqueueOption { return with(asynq.ProcessAt(t)) }

// MaxRetry bounds retries. The default is 25.
func MaxRetry(n int) EnqueueOption { return with(asynq.MaxRetry(n)) }

// Timeout cancels the handler's context after d.
func Timeout(d time.Duration) EnqueueOption { return with(asynq.Timeout(d)) }

// ID makes enqueueing the same ID twice fail with gest.CodeConflict.
func ID(id string) EnqueueOption { return with(asynq.TaskID(id)) }

// Unique refuses an identical job for ttl, with gest.CodeConflict.
func Unique(ttl time.Duration) EnqueueOption { return with(asynq.Unique(ttl)) }

// Header attaches a header that guards can read.
func Header(name, value string) EnqueueOption {
	return func(e *enqueue) { e.headers[name] = value }
}

// Enqueue stores a job and returns its ID.
func (c *Client) Enqueue(ctx context.Context, jobType string, payload any, opts ...EnqueueOption) (string, error) {
	e := enqueue{headers: map[string]string{}}
	if ec, ok := gest.FromContext(ctx); ok { // keep the trace connected
		for _, h := range []string{"traceparent", "tracestate"} {
			if v := ec.Header(h); v != "" {
				e.headers[h] = v
			}
		}
	}
	for _, o := range opts {
		o(&e)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("queue: encode %s: %w", jobType, err)
	}
	body, err := json.Marshal(envelope{Headers: e.headers, Data: data})
	if err != nil {
		return "", err
	}
	info, err := c.c.EnqueueContext(ctx, asynq.NewTask(jobType, body), e.opts...)
	switch {
	case errors.Is(err, asynq.ErrDuplicateTask), errors.Is(err, asynq.ErrTaskIDConflict):
		return "", gest.Conflict("job already enqueued").Wrap(err)
	case err != nil:
		return "", gest.Unavailable("job queue unavailable").Wrap(err)
	}
	return info.ID, nil
}

// Worker is the job transport.
type Worker struct {
	cfg Config
	rt  *gest.Runtime
	mux *asynq.ServeMux
	srv *asynq.Server
	n   int
}

// New creates the transport. Most applications use Module instead.
func New(cfg Config) *Worker {
	if cfg.ShutdownTimeout <= 0 {
		cfg.ShutdownTimeout = 25 * time.Second
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 10
	}
	return &Worker{cfg: cfg}
}

// Kinds implements gest.Transport.
func (w *Worker) Kinds() []gest.Kind { return []gest.Kind{gest.KindJob} }

// Mount implements gest.Transport.
func (w *Worker) Mount(rt *gest.Runtime, routes []*gest.Route) error {
	w.rt, w.mux, w.n = rt, asynq.NewServeMux(), len(routes)
	byType := map[string]*gest.Route{}
	for _, r := range routes {
		if r.Pattern() == "" {
			return fmt.Errorf("%s: job type is empty", r.Name())
		}
		byType[r.Pattern()] = r
	}
	// asynq's own mux matches prefixes, which would send "image.resize.big" to
	// the handler of "image.resize".
	w.mux.Use(func(asynq.Handler) asynq.Handler {
		return asynq.HandlerFunc(func(ctx context.Context, t *asynq.Task) error {
			r := byType[t.Type()]
			if r == nil {
				return fmt.Errorf("no handler for job type %q", t.Type())
			}
			return w.process(ctx, r, t)
		})
	})
	return nil
}

func (w *Worker) process(ctx context.Context, r *gest.Route, t *asynq.Task) error {
	var env envelope
	if err := json.Unmarshal(t.Payload(), &env); err != nil {
		return fmt.Errorf("malformed job: %w: %w", err, asynq.SkipRetry)
	}
	_, err := w.rt.Execute(ctx, r, gest.Input{Raw: t, Header: func(k string) string { return env.Headers[k] },
		Decode: func(into any) error { return json.Unmarshal(env.Data, into) }})
	if err == nil {
		return nil
	}
	if e := gest.AsError(err); !e.Retryable() {
		w.rt.Logger().Error("job archived", "type", t.Type(), "route", r.Name(), "error", e)
		return fmt.Errorf("%w: %w", err, asynq.SkipRetry)
	}
	return err
}

// Start implements gest.Transport.
func (w *Worker) Start(context.Context) error {
	if w.n == 0 {
		return nil
	}
	if w.cfg.Redis == nil {
		return errors.New("queue: Config.Redis is required")
	}
	c := asynq.Config{Concurrency: w.cfg.Concurrency, Queues: w.cfg.Queues, ShutdownTimeout: w.cfg.ShutdownTimeout,
		DelayedTaskCheckInterval: w.cfg.PollInterval, Logger: logger{w.rt.Logger()}, LogLevel: asynq.WarnLevel}
	if w.cfg.RetryDelay != nil {
		c.RetryDelayFunc = func(n int, _ error, _ *asynq.Task) time.Duration { return w.cfg.RetryDelay(n) }
	}
	srv := asynq.NewServer(w.cfg.Redis, c)
	if err := srv.Ping(); err != nil {
		return fmt.Errorf("queue: redis: %w", err)
	}
	if err := srv.Start(w.mux); err != nil {
		return err
	}
	w.srv = srv
	return nil
}

// Stop implements gest.Transport.
func (w *Worker) Stop(ctx context.Context) error {
	if w.srv == nil {
		return nil
	}
	done := make(chan struct{})
	go func() { w.srv.Shutdown(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("queue: jobs were still running: %w", ctx.Err())
	}
}

type logger struct{ l *slog.Logger }

func (l logger) Debug(a ...any) { l.l.Debug(fmt.Sprint(a...)) }
func (l logger) Info(a ...any)  { l.l.Info(fmt.Sprint(a...)) }
func (l logger) Warn(a ...any)  { l.l.Warn(fmt.Sprint(a...)) }
func (l logger) Error(a ...any) { l.l.Error(fmt.Sprint(a...)) }

// Fatal must not exit: the application decides when to stop.
func (l logger) Fatal(a ...any) { l.l.Error(fmt.Sprint(a...)) }
