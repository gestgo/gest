// Package rabbitmq is the RabbitMQ driver of the msg package.
//
// Events go through one topic exchange to a quorum queue per group and
// subject. A failed event waits in a "<queue>.retry.<delay>" queue and then
// returns to its own queue. Requests use direct reply-to.
package rabbitmq

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/extension/msg"
)

// Config configures the connection.
type Config struct {
	URL string
	// Exchange is the topic exchange for events. The default is "gest".
	Exchange string
	// AMQP configures TLS, heartbeats and authentication.
	AMQP amqp.Config
	// ReconnectDelay is the wait between attempts to reconnect. The default is
	// two seconds.
	ReconnectDelay time.Duration
}

const headerAttempt = "gest-attempt"

// Driver implements msg.Driver. It reconnects, and then restores its queues
// and consumers.
type Driver struct {
	cfg Config
	log *slog.Logger

	mu       sync.Mutex
	session  *session
	setups   []func(context.Context, *session) error
	stopping bool

	work   sync.WaitGroup
	ctx    context.Context
	cancel context.CancelFunc
}

// session is everything that dies with one connection.
type session struct {
	conn *amqp.Connection
	pub  *amqp.Channel // events, with confirms
	rpc  *amqp.Channel // requests and their replies

	mu        sync.Mutex
	pending   map[string]chan result
	consumers []consumer
	closed    bool
}

type consumer struct {
	ch   *amqp.Channel
	tag  string
	done chan struct{}
}

type result struct {
	m   msg.Message
	err error
}

// New creates a driver.
func New(cfg Config) *Driver {
	if cfg.Exchange == "" {
		cfg.Exchange = "gest"
	}
	if cfg.ReconnectDelay <= 0 {
		cfg.ReconnectDelay = 2 * time.Second
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Driver{cfg: cfg, ctx: ctx, cancel: cancel}
}

// Capabilities implements msg.Driver.
func (*Driver) Capabilities() msg.Capabilities {
	return msg.Capabilities{Requests: true, DurableEvents: true, EphemeralEvents: true, Groups: true}
}

// Connect implements msg.Driver.
func (d *Driver) Connect(_ context.Context, log *slog.Logger) error {
	d.log = log
	s, err := d.dial()
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.session = s
	d.mu.Unlock()
	go d.supervise(s)
	return nil
}

func (d *Driver) dial() (*session, error) {
	conn, err := amqp.DialConfig(d.cfg.URL, d.cfg.AMQP)
	if err != nil {
		return nil, err
	}
	s := &session{conn: conn, pending: map[string]chan result{}}
	if err := s.open(d.cfg.Exchange); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return s, nil
}

func (s *session) open(exchange string) (err error) {
	if s.pub, err = s.conn.Channel(); err != nil {
		return err
	}
	if err = s.pub.ExchangeDeclare(exchange, "topic", true, false, false, false, nil); err != nil {
		return err
	}
	if err = s.pub.Confirm(false); err != nil {
		return err
	}
	if s.rpc, err = s.conn.Channel(); err != nil {
		return err
	}
	replies, err := s.rpc.Consume("amq.rabbitmq.reply-to", "", true, false, false, false, nil)
	if err != nil {
		return err
	}
	returns := s.rpc.NotifyReturn(make(chan amqp.Return, 16))
	go func() {
		for r := range replies {
			s.settle(r.CorrelationId, result{m: decode(r.RoutingKey, r)})
		}
		s.failAll()
	}()
	go func() {
		for r := range returns {
			s.settle(r.CorrelationId, result{err: gest.Unavailable("nobody serves %s", strings.TrimPrefix(r.RoutingKey, rpcPrefix))})
		}
	}()
	return nil
}

func (s *session) settle(id string, r result) {
	s.mu.Lock()
	ch := s.pending[id]
	delete(s.pending, id)
	s.mu.Unlock()
	if ch != nil {
		ch <- r
	}
}

func (s *session) failAll() {
	s.mu.Lock()
	s.closed = true
	pending := s.pending
	s.pending = map[string]chan result{}
	s.mu.Unlock()
	for _, ch := range pending {
		ch <- result{err: errConnection}
	}
}

var errConnection = errors.New("rabbitmq: connection lost")

func (d *Driver) supervise(s *session) {
	for {
		// A channel that breaks alone also breaks its consumers, so any closed
		// channel restarts the whole connection.
		reason := <-merge(s.conn.NotifyClose(make(chan *amqp.Error, 1)), s.pub.NotifyClose(make(chan *amqp.Error, 1)), s.rpc.NotifyClose(make(chan *amqp.Error, 1)))
		_ = s.conn.Close()
		if d.ctx.Err() != nil {
			return
		}
		d.log.Warn("rabbitmq disconnected", "error", reason)
		for {
			select {
			case <-time.After(d.cfg.ReconnectDelay):
			case <-d.ctx.Done():
				return
			}
			next, err := d.dial()
			if err == nil {
				err = d.restore(next)
			}
			if err == nil {
				s = next
				d.log.Info("rabbitmq reconnected")
				break
			}
			d.log.Warn("rabbitmq reconnect failed", "error", err)
		}
	}
}

func merge(cs ...chan *amqp.Error) <-chan *amqp.Error {
	out := make(chan *amqp.Error, len(cs))
	for _, c := range cs {
		go func() { out <- <-c }()
	}
	return out
}

func (d *Driver) restore(s *session) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.stopping {
		ctx, cancel := context.WithTimeout(d.ctx, 30*time.Second)
		defer cancel()
		for _, setup := range d.setups {
			if err := setup(ctx, s); err != nil {
				_ = s.conn.Close()
				return err
			}
		}
	}
	if d.ctx.Err() != nil {
		_ = s.conn.Close()
		return d.ctx.Err()
	}
	d.session = s
	return nil
}

func (d *Driver) current() (*session, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.session == nil || d.session.conn.IsClosed() {
		return nil, errConnection
	}
	return d.session, nil
}

func encode(m msg.Message) amqp.Publishing {
	h := amqp.Table{}
	for k, v := range m.Headers {
		h[k] = v
	}
	mode := amqp.Persistent
	if m.Ephemeral {
		mode = amqp.Transient
	}
	return amqp.Publishing{MessageId: m.ID, Timestamp: m.Time, Headers: h, Body: m.Data, DeliveryMode: mode, ContentType: "application/json"}
}

func decode(subject string, d amqp.Delivery) msg.Message {
	m := msg.Message{ID: d.MessageId, Subject: subject, Time: d.Timestamp, Data: d.Body, Headers: map[string]string{}}
	for k, v := range d.Headers {
		if s, ok := v.(string); ok {
			m.Headers[strings.ToLower(k)] = s
		}
	}
	return m
}

// Publish implements msg.Driver.
func (d *Driver) Publish(ctx context.Context, m msg.Message) error {
	return d.publish(ctx, d.cfg.Exchange, m.Subject, encode(m))
}

func (d *Driver) publish(ctx context.Context, exchange, key string, p amqp.Publishing) error {
	s, err := d.current()
	if err != nil {
		return err
	}
	c, err := s.pub.PublishWithDeferredConfirmWithContext(ctx, exchange, key, false, false, p)
	if err != nil {
		return err
	}
	ok, err := c.WaitContext(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("rabbitmq: broker refused the message")
	}
	return nil
}

const rpcPrefix = "rpc."

// Request implements msg.Driver.
func (d *Driver) Request(ctx context.Context, m msg.Message) (msg.Message, error) {
	s, err := d.current()
	if err != nil {
		return msg.Message{}, err
	}
	out := make(chan result, 1)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return msg.Message{}, errConnection
	}
	s.pending[m.ID] = out
	s.mu.Unlock()
	defer s.settle(m.ID, result{})

	p := encode(m)
	p.CorrelationId, p.ReplyTo, p.DeliveryMode = m.ID, "amq.rabbitmq.reply-to", amqp.Transient
	if deadline, ok := ctx.Deadline(); ok { // nobody waits for the reply after that
		p.Expiration = strconv.FormatInt(max(time.Until(deadline).Milliseconds(), 1), 10)
	}
	if err := s.rpc.PublishWithContext(ctx, "", rpcPrefix+m.Subject, true, false, p); err != nil {
		return msg.Message{}, err
	}
	select {
	case r := <-out:
		return r.m, r.err
	case <-ctx.Done():
		return msg.Message{}, ctx.Err()
	}
}

// ServeRequests implements msg.Driver.
func (d *Driver) ServeRequests(ctx context.Context, s msg.Subscription, h func(context.Context, msg.Message) msg.Message) error {
	queue := rpcPrefix + s.Subject
	return d.setup(ctx, func(_ context.Context, ses *session) error {
		ch, err := ses.conn.Channel()
		if err != nil {
			return err
		}
		// Gone with its last consumer, so that callers notice at
		// once when nobody serves the subject.
		if _, err := ch.QueueDeclare(queue, true, true, false, false, nil); err != nil {
			return err
		}
		return d.consume(ses, ch, queue, s.Concurrency, func(del amqp.Delivery) {
			reply := encode(h(d.ctx, decode(s.Subject, del)))
			reply.CorrelationId, reply.DeliveryMode = del.CorrelationId, amqp.Transient
			err := ch.PublishWithContext(d.ctx, "", del.ReplyTo, false, false, reply)
			if err = errors.Join(err, del.Ack(false)); err != nil {
				d.log.Error("reply not sent", "subject", s.Subject, "error", err)
			}
		})
	})
}

// SubscribeEvents implements msg.Driver.
func (d *Driver) SubscribeEvents(ctx context.Context, s msg.Subscription, h func(context.Context, msg.Delivery) msg.Verdict) error {
	queue := s.Group + ":" + s.Subject
	retryQueue := func(attempt int) (string, int64) {
		ms := max(s.Backoff(attempt).Milliseconds(), 1)
		return fmt.Sprintf("%s.retry.%dms", queue, ms), ms
	}
	return d.setup(ctx, func(_ context.Context, ses *session) error {
		ch, err := ses.conn.Channel()
		if err != nil {
			return err
		}
		args := amqp.Table{"x-queue-type": "quorum", "x-delivery-limit": int64(-1)} // the msg package counts attempts
		if s.Ephemeral {
			args = amqp.Table{"x-expires": int64(60_000)} // disappears a minute after its last consumer
		}
		if _, err := ch.QueueDeclare(queue, true, false, false, false, args); err != nil {
			return err
		}
		if err := ch.QueueBind(queue, s.Subject, d.cfg.Exchange, false, nil); err != nil {
			return err
		}
		for attempt := 1; attempt <= s.MaxAttempts && !s.Ephemeral; attempt++ {
			name, ms := retryQueue(attempt)
			if _, err := ch.QueueDeclare(name, true, false, false, false, amqp.Table{
				"x-queue-type": "quorum", "x-message-ttl": ms, "x-dead-letter-exchange": "", "x-dead-letter-routing-key": queue,
				"x-dead-letter-strategy": "at-least-once", "x-overflow": "reject-publish",
			}); err != nil {
				return err
			}
		}
		if s.DeadLetter != "" { // keep dead letters even when nobody consumes them
			if _, err := ch.QueueDeclare(s.DeadLetter, true, false, false, false, amqp.Table{"x-queue-type": "quorum"}); err != nil {
				return err
			}
			if err := ch.QueueBind(s.DeadLetter, s.DeadLetter, d.cfg.Exchange, false, nil); err != nil {
				return err
			}
		}
		return d.consume(ses, ch, queue, s.Concurrency, func(del amqp.Delivery) {
			// Our own retries are counted in a header; the broker counts
			// deliveries that were lost with a connection.
			before := integer(del.Headers[headerAttempt])
			attempt := before + integer(del.Headers["x-delivery-count"]) + 1
			m := decode(s.Subject, del)
			v := h(d.ctx, msg.Delivery{Message: m, Attempt: attempt})
			if v.Retry {
				p := encode(m)
				p.Headers[headerAttempt] = int64(attempt)
				name, _ := retryQueue(min(attempt, max(s.MaxAttempts, 1)))
				if err := d.publish(d.ctx, "", name, p); err != nil {
					d.log.Error("retry not queued, event returns to its queue", "subject", s.Subject, "error", err)
					_ = del.Nack(false, true)
					return
				}
			}
			if err := del.Ack(false); err != nil {
				d.log.Error("event not acknowledged, it will be delivered again", "subject", s.Subject, "error", err)
			}
		})
	})
}

func integer(v any) int {
	switch n := v.(type) {
	case int64:
		return int(n)
	case int32:
		return int(n)
	default:
		return 0
	}
}

// setup runs f now and after every reconnect.
func (d *Driver) setup(ctx context.Context, f func(context.Context, *session) error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.session == nil {
		return errConnection
	}
	if err := f(ctx, d.session); err != nil {
		return err
	}
	d.setups = append(d.setups, f)
	return nil
}

func (d *Driver) consume(s *session, ch *amqp.Channel, queue string, concurrency int, h func(amqp.Delivery)) error {
	if err := ch.Qos(concurrency, 0, false); err != nil {
		return err
	}
	tag := "gest-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	deliveries, err := ch.Consume(queue, tag, false, false, false, false, nil)
	if err != nil {
		return err
	}
	c := consumer{ch: ch, tag: tag, done: make(chan struct{})}
	s.mu.Lock()
	s.consumers = append(s.consumers, c)
	s.mu.Unlock()
	go func() {
		defer close(c.done)
		for del := range deliveries { // Qos bounds the number of goroutines
			d.work.Add(1)
			go func() { defer d.work.Done(); h(del) }()
		}
		d.mu.Lock()
		stopping := d.stopping
		d.mu.Unlock()
		if !stopping { // the queue was deleted or the channel broke
			_ = s.conn.Close()
		}
	}()
	return nil
}

// StopReceiving implements msg.Driver.
func (d *Driver) StopReceiving(ctx context.Context) error {
	d.mu.Lock()
	d.stopping = true
	s := d.session
	d.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if s != nil {
			s.mu.Lock()
			consumers := s.consumers
			s.mu.Unlock()
			for _, c := range consumers {
				_ = c.ch.Cancel(c.tag, false)
				<-c.done
			}
		}
		d.work.Wait()
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("rabbitmq: handlers were still running: %w", ctx.Err())
	}
}

// Close implements msg.Driver.
func (d *Driver) Close(context.Context) error {
	d.cancel()
	d.mu.Lock()
	s := d.session
	d.mu.Unlock()
	if s == nil || s.conn.IsClosed() {
		return nil
	}
	return s.conn.Close()
}
