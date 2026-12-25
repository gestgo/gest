// Package nats is the NATS driver of the msg package. Durable events use
// JetStream; requests and ephemeral events use core NATS.
package nats

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/extension/msg"
)

// Config configures the connection.
type Config struct {
	URL     string
	Options []nats.Option
	// Streams are created or updated on connect. Every durable event and dead
	// letter subject must belong to a stream; request subjects must not.
	Streams []jetstream.StreamConfig
	// AckWait is how long after a crash events are delivered again. Running
	// handlers extend it, so it does not limit them. The default is 30s.
	AckWait time.Duration
}

// Driver implements msg.Driver.
type Driver struct {
	cfg Config
	log *slog.Logger
	nc  *nats.Conn
	js  jetstream.JetStream

	mu     sync.Mutex
	stops  []func(context.Context) error
	work   sync.WaitGroup
	ctx    context.Context
	cancel context.CancelFunc
}

// New creates a driver.
func New(cfg Config) *Driver {
	if cfg.AckWait <= 0 {
		cfg.AckWait = 30 * time.Second
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Driver{cfg: cfg, ctx: ctx, cancel: cancel}
}

// Capabilities implements msg.Driver.
func (*Driver) Capabilities() msg.Capabilities {
	return msg.Capabilities{Requests: true, DurableEvents: true, EphemeralEvents: true, Groups: true}
}

// Connect implements msg.Driver.
func (d *Driver) Connect(ctx context.Context, log *slog.Logger) error {
	d.log = log
	opts := append([]nats.Option{
		nats.MaxReconnects(-1),
		nats.ErrorHandler(func(_ *nats.Conn, s *nats.Subscription, err error) {
			subject := ""
			if s != nil {
				subject = s.Subject
			}
			log.Error("nats error", "subject", subject, "error", err)
		}),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			if err != nil {
				log.Warn("nats disconnected", "error", err)
			}
		}),
		nats.ReconnectHandler(func(*nats.Conn) { log.Info("nats reconnected") }),
	}, d.cfg.Options...)
	nc, err := nats.Connect(d.cfg.URL, opts...)
	if err != nil {
		return err
	}
	js, err := jetstream.New(nc)
	if err == nil {
		for _, s := range d.cfg.Streams {
			if _, err = js.CreateOrUpdateStream(ctx, s); err != nil {
				err = fmt.Errorf("stream %s: %w", s.Name, err)
				break
			}
		}
	}
	if err != nil {
		nc.Close()
		return err
	}
	d.nc, d.js = nc, js
	return nil
}

const (
	headerID   = "gest-id"
	headerTime = "gest-time"
)

func encode(m msg.Message) *nats.Msg {
	h := nats.Header{headerID: {m.ID}, headerTime: {m.Time.Format(time.RFC3339Nano)}}
	for k, v := range m.Headers {
		h[k] = []string{v}
	}
	return &nats.Msg{Subject: m.Subject, Data: m.Data, Header: h}
}

func decode(subject string, h nats.Header, data []byte) msg.Message {
	m := msg.Message{Subject: subject, Data: data, Headers: map[string]string{}}
	for k, v := range h {
		if len(v) == 0 {
			continue
		}
		switch k = strings.ToLower(k); k {
		case headerID:
			m.ID = v[0]
		case headerTime:
			m.Time, _ = time.Parse(time.RFC3339Nano, v[0])
		default:
			m.Headers[k] = v[0]
		}
	}
	return m
}

// Publish implements msg.Driver.
func (d *Driver) Publish(ctx context.Context, m msg.Message) error {
	if m.Ephemeral {
		return d.nc.PublishMsg(encode(m))
	}
	_, err := d.js.PublishMsg(ctx, encode(m), jetstream.WithMsgID(m.ID))
	if errors.Is(err, jetstream.ErrNoStreamResponse) {
		return fmt.Errorf("no stream stores %q: %w", m.Subject, err)
	}
	return err
}

// Request implements msg.Driver.
func (d *Driver) Request(ctx context.Context, m msg.Message) (msg.Message, error) {
	r, err := d.nc.RequestMsgWithContext(ctx, encode(m))
	if errors.Is(err, nats.ErrNoResponders) {
		return msg.Message{}, gest.Unavailable("nobody serves %s", m.Subject).Wrap(err)
	}
	if err != nil {
		return msg.Message{}, err
	}
	return decode(r.Subject, r.Header, r.Data), nil
}

// ServeRequests implements msg.Driver.
func (d *Driver) ServeRequests(ctx context.Context, s msg.Subscription, h func(context.Context, msg.Message) msg.Message) error {
	// A stream acknowledges what it stores, and callers would take that
	// acknowledgement for the reply.
	stream, err := d.js.StreamNameBySubject(ctx, s.Subject)
	switch {
	case err == nil:
		return fmt.Errorf("stream %s stores this subject; request subjects must not belong to a stream", stream)
	case !errors.Is(err, jetstream.ErrStreamNotFound) && !errors.Is(err, nats.ErrNoResponders) && !errors.Is(err, jetstream.ErrJetStreamNotEnabled):
		return err
	}
	return d.subscribe(ctx, s, func(m *nats.Msg) {
		if err := m.RespondMsg(encode(h(d.ctx, decode(m.Subject, m.Header, m.Data)))); err != nil {
			d.log.Error("reply not sent", "subject", s.Subject, "error", err)
		}
	})
}

func (d *Driver) subscribe(ctx context.Context, s msg.Subscription, h func(*nats.Msg)) error {
	slots := make(chan struct{}, s.Concurrency)
	sub, err := d.nc.QueueSubscribe(s.Subject, s.Group, func(m *nats.Msg) {
		slots <- struct{}{}
		d.work.Add(1)
		go func() {
			defer func() { <-slots; d.work.Done() }()
			h(m)
		}()
	})
	if err != nil {
		return err
	}
	closed := make(chan struct{})
	sub.SetClosedHandler(func(string) { close(closed) })
	d.onStop(func(ctx context.Context) error {
		if err := sub.Drain(); err != nil {
			return err
		}
		return wait(ctx, closed)
	})
	return d.nc.FlushWithContext(ctx) // the server knows about it now
}

// SubscribeEvents implements msg.Driver.
func (d *Driver) SubscribeEvents(ctx context.Context, s msg.Subscription, h func(context.Context, msg.Delivery) msg.Verdict) error {
	if s.Ephemeral {
		return d.subscribe(ctx, s, func(m *nats.Msg) {
			h(d.ctx, msg.Delivery{Message: decode(m.Subject, m.Header, m.Data), Attempt: 1})
		})
	}
	if s.DeadLetter != "" {
		if _, err := d.js.StreamNameBySubject(ctx, s.DeadLetter); err != nil {
			return fmt.Errorf("no stream stores dead letter subject %q: %w", s.DeadLetter, err)
		}
	}
	stream, err := d.js.StreamNameBySubject(ctx, s.Subject)
	if err != nil {
		return fmt.Errorf("no stream stores this subject; add one to Config.Streams: %w", err)
	}
	cons, err := d.js.CreateOrUpdateConsumer(ctx, stream, jetstream.ConsumerConfig{
		Durable:       durable(s.Group, s.Subject),
		FilterSubject: s.Subject,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       d.cfg.AckWait,
		MaxDeliver:    -1, // the msg package counts attempts
	})
	if err != nil {
		return err
	}
	slots := make(chan struct{}, s.Concurrency)
	cc, err := cons.Consume(func(m jetstream.Msg) {
		slots <- struct{}{}
		d.work.Add(1)
		go func() {
			defer func() { <-slots; d.work.Done() }()
			d.handle(m, h)
		}()
	}, jetstream.PullMaxMessages(s.Concurrency), jetstream.ConsumeErrHandler(func(_ jetstream.ConsumeContext, err error) {
		d.log.Warn("nats consumer", "subject", s.Subject, "error", err)
	}))
	if err != nil {
		return err
	}
	d.onStop(func(ctx context.Context) error {
		cc.Drain()
		return wait(ctx, cc.Closed())
	})
	return nil
}

func (d *Driver) handle(m jetstream.Msg, h func(context.Context, msg.Delivery) msg.Verdict) {
	attempt := 1
	if meta, err := m.Metadata(); err == nil {
		attempt = int(meta.NumDelivered) //nolint:gosec // a delivery count fits
	}
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(d.cfg.AckWait / 3)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				_ = m.InProgress()
			case <-done:
				return
			}
		}
	}()
	v := h(d.ctx, msg.Delivery{Message: decode(m.Subject(), m.Headers(), m.Data()), Attempt: attempt})
	close(done)
	var err error
	if v.Retry {
		err = m.NakWithDelay(v.Delay)
	} else {
		err = m.Ack()
	}
	if err != nil {
		d.log.Error("event not acknowledged, it will be delivered again", "subject", m.Subject(), "error", err)
	}
}

// durable builds a consumer name. NATS forbids some characters in names, and
// the hash keeps names distinct after replacing them.
func durable(group, subject string) string {
	sum := sha256.Sum256([]byte(group + "\x00" + subject))
	clean := strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, group)
	return clean + "-" + hex.EncodeToString(sum[:4])
}

func (d *Driver) onStop(f func(context.Context) error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stops = append(d.stops, f)
}

func wait(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("nats: handlers were still running: %w", ctx.Err())
	}
}

// StopReceiving implements msg.Driver.
func (d *Driver) StopReceiving(ctx context.Context) error {
	d.mu.Lock()
	stops := d.stops
	d.stops = nil
	d.mu.Unlock()
	var errs []error
	for _, stop := range stops {
		errs = append(errs, stop(ctx))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() { d.work.Wait(); close(done) }()
	return wait(ctx, done)
}

// Close implements msg.Driver.
func (d *Driver) Close(ctx context.Context) error {
	d.cancel()
	if d.nc == nil {
		return nil
	}
	defer d.nc.Close()
	if d.nc.IsClosed() || ctx.Err() != nil {
		return ctx.Err()
	}
	if _, ok := ctx.Deadline(); !ok {
		return d.nc.FlushTimeout(5 * time.Second)
	}
	return d.nc.FlushWithContext(ctx)
}
