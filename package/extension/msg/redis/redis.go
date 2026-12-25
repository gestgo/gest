// Package redis is the Redis Pub/Sub driver of the msg package. Pub/Sub stores
// nothing and has no consumer groups, so it only carries ephemeral events that
// every instance receives, such as cache invalidations.
package redis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/extension/msg"
)

// Driver implements msg.Driver.
type Driver struct {
	opts   *redis.UniversalOptions
	c      redis.UniversalClient
	log    *slog.Logger
	mu     sync.Mutex
	subs   []*redis.PubSub
	loops  sync.WaitGroup
	ctx    context.Context
	cancel context.CancelFunc
}

// New creates a driver.
func New(opts *redis.UniversalOptions) *Driver {
	ctx, cancel := context.WithCancel(context.Background())
	return &Driver{opts: opts, ctx: ctx, cancel: cancel}
}

// Capabilities implements msg.Driver.
func (*Driver) Capabilities() msg.Capabilities { return msg.Capabilities{EphemeralEvents: true} }

// Connect implements msg.Driver.
func (d *Driver) Connect(ctx context.Context, log *slog.Logger) error {
	c := redis.NewUniversalClient(d.opts)
	if err := c.Ping(ctx).Err(); err != nil {
		return errors.Join(err, c.Close())
	}
	d.c, d.log = c, log
	return nil
}

type wire struct {
	ID      string            `json:"id"`
	Time    time.Time         `json:"time"`
	Headers map[string]string `json:"headers,omitempty"`
	Data    json.RawMessage   `json:"data"`
}

// Publish implements msg.Driver.
func (d *Driver) Publish(ctx context.Context, m msg.Message) error {
	if !m.Ephemeral {
		return errors.New("redis pub/sub cannot store events; pass msg.NotStored() to accept that")
	}
	b, err := json.Marshal(wire{m.ID, m.Time, m.Headers, m.Data})
	if err != nil {
		return err
	}
	return d.c.Publish(ctx, m.Subject, b).Err()
}

// Request implements msg.Driver.
func (*Driver) Request(context.Context, msg.Message) (msg.Message, error) {
	return msg.Message{}, gest.NewError(gest.CodeInternal, "redis does not support requests")
}

// ServeRequests implements msg.Driver.
func (*Driver) ServeRequests(context.Context, msg.Subscription, func(context.Context, msg.Message) msg.Message) error {
	return errors.New("redis does not support requests")
}

// SubscribeEvents implements msg.Driver.
func (d *Driver) SubscribeEvents(ctx context.Context, s msg.Subscription, h func(context.Context, msg.Delivery) msg.Verdict) error {
	sub := d.c.Subscribe(d.ctx, s.Subject)
	if _, err := sub.Receive(ctx); err != nil { // waits for the confirmation
		return errors.Join(err, sub.Close())
	}
	d.mu.Lock()
	d.subs = append(d.subs, sub)
	d.mu.Unlock()
	d.loops.Add(1)
	go func() {
		defer d.loops.Done()
		var work sync.WaitGroup
		defer work.Wait()
		slots := make(chan struct{}, s.Concurrency)
		for m := range sub.Channel() { // reconnects by itself, ends on Close
			var w wire
			if err := json.Unmarshal([]byte(m.Payload), &w); err != nil {
				d.log.Error("malformed event dropped", "subject", s.Subject, "error", err)
				continue
			}
			slots <- struct{}{}
			work.Add(1)
			go func() {
				defer func() { <-slots; work.Done() }()
				h(d.ctx, msg.Delivery{Attempt: 1, Message: msg.Message{ID: w.ID, Subject: m.Channel, Time: w.Time, Headers: w.Headers, Data: w.Data, Ephemeral: true}})
			}()
		}
	}()
	return nil
}

// StopReceiving implements msg.Driver.
func (d *Driver) StopReceiving(ctx context.Context) error {
	d.mu.Lock()
	subs := d.subs
	d.subs = nil
	d.mu.Unlock()
	for _, s := range subs {
		_ = s.Close()
	}
	done := make(chan struct{})
	go func() { d.loops.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("redis: handlers were still running: %w", ctx.Err())
	}
}

// Close implements msg.Driver.
func (d *Driver) Close(context.Context) error {
	d.cancel()
	if d.c == nil {
		return nil
	}
	return d.c.Close()
}
