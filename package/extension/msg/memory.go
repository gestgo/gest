package msg

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/gestgo/gest/package/core/gest"
)

// Memory is a Driver inside the process, for tests and local development. It
// stores nothing: events reach only handlers that are already subscribed.
type Memory struct {
	mu      sync.Mutex
	groups  map[string][]*memorySub // by subject
	servers map[string]*memorySub
	drain   gest.Drainer
}

type memorySub struct {
	s     Subscription
	slots chan struct{}
	event func(context.Context, Delivery) Verdict
	serve func(context.Context, Message) Message
}

// NewMemory creates a driver. Applications that share it can talk.
func NewMemory() *Memory {
	return &Memory{groups: map[string][]*memorySub{}, servers: map[string]*memorySub{}}
}

// Capabilities implements Driver.
func (*Memory) Capabilities() Capabilities {
	return Capabilities{Requests: true, DurableEvents: true, EphemeralEvents: true, Groups: true}
}

// Connect implements Driver.
func (*Memory) Connect(context.Context, *slog.Logger) error { return nil }

// Close implements Driver.
func (*Memory) Close(context.Context) error { return nil }

// Publish implements Driver.
func (d *Memory) Publish(_ context.Context, m Message) error {
	d.mu.Lock()
	subs := append([]*memorySub(nil), d.groups[m.Subject]...)
	d.mu.Unlock()
	for _, s := range subs {
		m := m
		m.Headers = maps.Clone(m.Headers)
		if d.drain.Continue() == nil {
			go d.deliver(s, Delivery{Message: m, Attempt: 1})
		}
	}
	return nil
}

func (d *Memory) deliver(s *memorySub, del Delivery) {
	defer d.drain.End()
	s.slots <- struct{}{}
	v := s.event(context.Background(), del)
	<-s.slots
	if v.Retry {
		del.Attempt++
		time.AfterFunc(v.Delay, func() {
			if d.drain.Begin() == nil {
				d.deliver(s, del)
			}
		})
	}
}

// Request implements Driver.
func (d *Memory) Request(ctx context.Context, m Message) (Message, error) {
	d.mu.Lock()
	s := d.servers[m.Subject]
	d.mu.Unlock()
	if s == nil {
		return Message{}, gest.Unavailable("nobody serves %s", m.Subject)
	}
	if err := d.drain.Continue(); err != nil {
		return Message{}, err
	}
	out := make(chan Message, 1)
	go func() {
		defer d.drain.End()
		s.slots <- struct{}{}
		defer func() { <-s.slots }()
		out <- s.serve(context.Background(), m)
	}()
	select {
	case r := <-out:
		return r, nil
	case <-ctx.Done():
		return Message{}, ctx.Err()
	}
}

// SubscribeEvents implements Driver.
func (d *Memory) SubscribeEvents(_ context.Context, s Subscription, h func(context.Context, Delivery) Verdict) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, other := range d.groups[s.Subject] {
		if other.s.Group == s.Group {
			return errors.New("the memory driver allows one member per group")
		}
	}
	d.groups[s.Subject] = append(d.groups[s.Subject], &memorySub{s: s, slots: make(chan struct{}, s.Concurrency), event: h})
	return nil
}

// ServeRequests implements Driver.
func (d *Memory) ServeRequests(_ context.Context, s Subscription, h func(context.Context, Message) Message) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.servers[s.Subject] != nil {
		return errors.New("the memory driver allows one server per subject")
	}
	d.servers[s.Subject] = &memorySub{s: s, slots: make(chan struct{}, s.Concurrency), serve: h}
	return nil
}

// StopReceiving implements Driver.
func (d *Memory) StopReceiving(ctx context.Context) error { return d.drain.Drain(ctx) }
