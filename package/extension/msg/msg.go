// Package msg connects services through a message broker: requests that expect
// a reply, and events that do not. Drivers live in the subpackages nats,
// rabbitmq, kafka and redis.
package msg

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.uber.org/fx"

	"github.com/gestgo/gest/package/core/gest"
)

// Request declares a handler that replies to the caller.
func Request[In, Out any](subject string, fn func(context.Context, In) (Out, error)) gest.Route {
	return gest.NewRoute(gest.KindRequest, "", subject, fn)
}

// Event declares an event handler. Events are delivered at least once, so the
// handler must tolerate duplicates.
func Event[In any](subject string, fn func(context.Context, In) error) gest.Route {
	return gest.NewRoute(gest.KindEvent, "", subject, func(ctx context.Context, in In) (gest.Empty, error) {
		return gest.Empty{}, fn(ctx, in)
	})
}

type (
	groupKey       struct{}
	retryKey       struct{}
	backoffKey     struct{}
	deadLetterKey  struct{}
	concurrencyKey struct{}
	ephemeralKey   struct{}
)

// Group names the consumer group of an event handler. The default contains the
// controller and method name, so set it before renaming either: a new group
// starts over.
func Group(name string) gest.Option { return gest.Meta(groupKey{}, name) }

// Retry sets how often an event is attempted in total. The default is 5.
func Retry(attempts int) gest.Option { return gest.Meta(retryKey{}, attempts) }

// Backoff sets the wait after the first failure, which doubles up to limit.
// The default is one second up to one minute.
func Backoff(base, limit time.Duration) gest.Option {
	return gest.Meta(backoffKey{}, [2]time.Duration{base, limit})
}

// DeadLetter names the subject that receives events that failed for good.
// Without it they are logged and dropped.
func DeadLetter(subject string) gest.Option { return gest.Meta(deadLetterKey{}, subject) }

// Concurrency bounds deliveries handled at once by one process. The default is
// 16.
func Concurrency(n int) gest.Option { return gest.Meta(concurrencyKey{}, n) }

// Ephemeral accepts that events are lost while the handler is not connected,
// and that they are never retried.
func Ephemeral() gest.Option { return gest.Meta(ephemeralKey{}, true) }

// Config configures the broker connection.
type Config struct {
	// Service names this service; instances of one service share work.
	Service string
	Driver  Driver
	// RequestTimeout applies to Send when the context has no deadline. The
	// default is 5 seconds.
	RequestTimeout time.Duration
}

// Module connects to the broker, serves message routes and exports *Client.
func Module(cfg Config) *gest.Module { return ModuleFrom(gest.Value(cfg)) }

// ModuleFrom is Module with a Config built from injected dependencies.
func ModuleFrom(ctor any, imports ...*gest.Module) *gest.Module {
	return gest.NewModule("msg", gest.Global(), gest.Imports(imports...),
		gest.Providers(ctor, newClient), gest.Transports(newConsumer), gest.Exports[*Client]())
}

// Client sends messages.
type Client struct {
	driver  Driver
	timeout time.Duration
}

func newClient(lc fx.Lifecycle, rt *gest.Runtime, cfg Config) (*Client, error) {
	if cfg.Driver == nil {
		return nil, errors.New("msg: Config.Driver is required")
	}
	if cfg.Service == "" {
		return nil, errors.New("msg: Config.Service is required")
	}
	// The connection opens before any transport starts and closes after all
	// have stopped, so every handler can publish.
	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			if err := cfg.Driver.Connect(ctx, rt.Logger()); err != nil {
				return fmt.Errorf("msg: connect: %w", err)
			}
			return nil
		},
		OnStop: cfg.Driver.Close,
	})
	return NewClient(cfg.Driver, cfg.RequestTimeout), nil
}

// NewClient creates a client on a connected driver. Inject the one exported by
// Module instead when running inside an application.
func NewClient(d Driver, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &Client{driver: d, timeout: timeout}
}

// SendOption configures one message.
type SendOption func(*Message)

// Header attaches a header that guards can read.
func Header(name, value string) SendOption {
	return func(m *Message) { m.Headers[strings.ToLower(name)] = value }
}

// Key keeps messages with the same key in order on partitioned brokers.
func Key(key string) SendOption { return func(m *Message) { m.Key = key } }

// ID sets the message ID. Handlers and some brokers use it to drop duplicates.
func ID(id string) SendOption { return func(m *Message) { m.ID = id } }

// NotStored publishes for handlers declared with Ephemeral.
func NotStored() SendOption { return func(m *Message) { m.Ephemeral = true } }

func newMessage(ctx context.Context, subject string, payload any, opts []SendOption) (Message, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return Message{}, fmt.Errorf("msg: encode %s: %w", subject, err)
	}
	m := Message{ID: rand.Text(), Subject: subject, Time: time.Now().UTC(), Headers: map[string]string{}, Data: data}
	if ec, ok := gest.FromContext(ctx); ok { // keep the trace connected
		for _, h := range []string{"traceparent", "tracestate"} {
			if v := ec.Header(h); v != "" {
				m.Headers[h] = v
			}
		}
	}
	for _, o := range opts {
		o(&m)
	}
	return m, nil
}

// Emit publishes an event. It returns once the broker has accepted it.
func (c *Client) Emit(ctx context.Context, subject string, payload any, opts ...SendOption) error {
	m, err := newMessage(ctx, subject, payload, opts)
	if err != nil {
		return err
	}
	if err := c.driver.Publish(ctx, m); err != nil {
		return brokerError(err)
	}
	return nil
}

type reply struct {
	Data  json.RawMessage `json:"data,omitempty"`
	Error *gest.Error     `json:"error,omitempty"`
}

// Send calls a Request handler and waits for its reply. Errors returned by the
// handler arrive as *gest.Error with the same code.
func Send[Out any](ctx context.Context, c *Client, subject string, payload any, opts ...SendOption) (Out, error) {
	var out Out
	m, err := newMessage(ctx, subject, payload, opts)
	if err != nil {
		return out, err
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	res, err := c.driver.Request(ctx, m)
	if err != nil {
		return out, brokerError(err)
	}
	var r reply
	if err := json.Unmarshal(res.Data, &r); err != nil {
		return out, fmt.Errorf("msg: malformed reply from %s: %w", subject, err)
	}
	if r.Error != nil {
		return out, r.Error
	}
	if len(r.Data) > 0 {
		if err := json.Unmarshal(r.Data, &out); err != nil {
			return out, fmt.Errorf("msg: decode reply from %s: %w", subject, err)
		}
	}
	return out, nil
}

func brokerError(err error) error {
	var e *gest.Error
	if errors.As(err, &e) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return gest.AsError(err)
	}
	return gest.Unavailable("message broker unavailable").Wrap(err)
}

// consumer is the transport for message routes.
type consumer struct {
	cfg    Config
	rt     *gest.Runtime
	routes []*gest.Route
	subs   []Subscription
}

// newConsumer depends on Client so that the connection exists first.
func newConsumer(cfg Config, _ *Client) *consumer { return &consumer{cfg: cfg} }

// Kinds implements gest.Transport.
func (c *consumer) Kinds() []gest.Kind { return []gest.Kind{gest.KindRequest, gest.KindEvent} }

// Mount implements gest.Transport.
func (c *consumer) Mount(rt *gest.Runtime, routes []*gest.Route) error {
	c.rt, c.routes = rt, routes
	can := c.cfg.Driver.Capabilities()
	used := map[string]string{}
	for _, r := range routes {
		s := Subscription{Subject: r.Pattern(), Concurrency: 16, Group: c.cfg.Service, MaxAttempts: 1}
		if s.Subject == "" {
			return fmt.Errorf("%s: subject is empty", r.Name())
		}
		if n, ok := r.Value(concurrencyKey{}).(int); ok {
			s.Concurrency = n
		}
		if s.Concurrency < 1 {
			return fmt.Errorf("%s: concurrency must be positive", r.Name())
		}
		if r.Kind() == gest.KindRequest {
			if !can.Requests {
				return fmt.Errorf("%s: %T does not support requests", r.Name(), c.cfg.Driver)
			}
			c.subs = append(c.subs, s)
			continue
		}

		s.Ephemeral, _ = r.Value(ephemeralKey{}).(bool)
		attempts, hasRetry := r.Value(retryKey{}).(int)
		s.DeadLetter, _ = r.Value(deadLetterKey{}).(string)
		group, hasGroup := r.Value(groupKey{}).(string)
		switch {
		case s.Ephemeral && !can.EphemeralEvents:
			return fmt.Errorf("%s: %T does not support ephemeral events", r.Name(), c.cfg.Driver)
		case !s.Ephemeral && !can.DurableEvents:
			return fmt.Errorf("%s: %T loses events while the handler is not connected; add msg.Ephemeral() to accept that", r.Name(), c.cfg.Driver)
		case s.Ephemeral && (hasRetry || s.DeadLetter != ""):
			return fmt.Errorf("%s: ephemeral events cannot be retried or dead-lettered", r.Name())
		case hasGroup && !can.Groups:
			return fmt.Errorf("%s: %T has no consumer groups; every instance receives every event", r.Name(), c.cfg.Driver)
		case hasRetry && attempts < 1:
			return fmt.Errorf("%s: retry must allow at least one attempt", r.Name())
		case s.DeadLetter == s.Subject:
			return fmt.Errorf("%s: dead letters cannot go back to %q", r.Name(), s.Subject)
		}
		if s.Group = c.cfg.Service + "." + r.Name(); hasGroup {
			s.Group = group
		}
		key := s.Group + "\x00" + s.Subject
		if other := used[key]; other != "" {
			return fmt.Errorf("%s and %s share group %q on %q, so each event would reach only one of them", other, r.Name(), s.Group, s.Subject)
		}
		used[key] = r.Name()
		if !s.Ephemeral {
			s.MaxAttempts = 5
			if hasRetry {
				s.MaxAttempts = attempts
			}
		}
		bounds, ok := r.Value(backoffKey{}).([2]time.Duration)
		if !ok {
			bounds = [2]time.Duration{time.Second, time.Minute}
		}
		s.Backoff = func(attempt int) time.Duration {
			d := bounds[0]
			for i := 1; i < attempt && d < bounds[1]; i++ {
				d *= 2
			}
			return min(d, bounds[1])
		}
		c.subs = append(c.subs, s)
	}
	return nil
}

// Start implements gest.Transport.
func (c *consumer) Start(ctx context.Context) error {
	for i, r := range c.routes {
		s := c.subs[i]
		var err error
		if r.Kind() == gest.KindRequest {
			err = c.cfg.Driver.ServeRequests(ctx, s, func(ctx context.Context, m Message) Message { return c.reply(ctx, r, m) })
		} else {
			err = c.cfg.Driver.SubscribeEvents(ctx, s, func(ctx context.Context, d Delivery) Verdict { return c.deliver(ctx, r, s, d) })
		}
		if err != nil {
			return errors.Join(fmt.Errorf("%s: subscribe to %q: %w", r.Name(), s.Subject, err), c.Stop(ctx))
		}
	}
	return nil
}

// Stop implements gest.Transport.
func (c *consumer) Stop(ctx context.Context) error { return c.cfg.Driver.StopReceiving(ctx) }

func input(m Message, raw any) gest.Input {
	return gest.Input{
		Raw:    raw,
		Header: func(k string) string { return m.Headers[strings.ToLower(k)] },
		Decode: func(into any) error {
			if len(m.Data) == 0 {
				return nil
			}
			return json.Unmarshal(m.Data, into)
		},
	}
}

func (c *consumer) reply(ctx context.Context, r *gest.Route, m Message) Message {
	var res reply
	out, err := c.rt.Execute(ctx, r, input(m, m))
	if err == nil {
		if _, empty := out.(gest.Empty); !empty {
			res.Data, err = json.Marshal(out)
		}
	}
	if err != nil {
		res = reply{Error: gest.AsError(err)}
	}
	data, err := json.Marshal(res)
	if err != nil {
		c.rt.Logger().Error("encode reply", "route", r.Name(), "error", err)
		data = []byte(`{"error":{"code":"internal","message":"internal error"}}`)
	}
	return Message{ID: rand.Text(), Time: time.Now().UTC(), Headers: map[string]string{}, Data: data}
}

func (c *consumer) deliver(ctx context.Context, r *gest.Route, s Subscription, d Delivery) Verdict {
	// Reached only when the process died during earlier attempts: running the
	// handler again would likely kill it again.
	if d.Attempt > s.MaxAttempts {
		return c.bury(ctx, r, s, d, gest.NewError(gest.CodeInternal, "too many attempts"))
	}
	_, err := c.rt.Execute(ctx, r, input(d.Message, d))
	if err == nil {
		return Verdict{}
	}
	e := gest.AsError(err)
	if s.Ephemeral {
		c.rt.Logger().Error("event dropped", "subject", s.Subject, "route", r.Name(), "id", d.ID, "error", e)
		return Verdict{}
	}
	if e.Retryable() && d.Attempt < s.MaxAttempts {
		return Verdict{Retry: true, Delay: s.Backoff(d.Attempt)}
	}
	return c.bury(ctx, r, s, d, e)
}

func (c *consumer) bury(ctx context.Context, r *gest.Route, s Subscription, d Delivery, cause *gest.Error) Verdict {
	log := c.rt.Logger().With("subject", s.Subject, "route", r.Name(), "id", d.ID, "attempts", d.Attempt, "error", cause)
	if s.DeadLetter == "" {
		log.Error("event dropped")
		return Verdict{}
	}
	m := d.Message
	m.Subject = s.DeadLetter
	m.Headers = map[string]string{}
	for k, v := range d.Headers {
		m.Headers[k] = v
	}
	// A new ID, because brokers that drop duplicates would drop this message.
	m.ID = d.ID + ":" + s.Group
	m.Headers["gest-original-id"] = d.ID
	m.Headers["gest-original-subject"] = s.Subject
	m.Headers["gest-group"] = s.Group
	m.Headers["gest-attempts"] = strconv.Itoa(d.Attempt)
	m.Headers["gest-error-code"] = string(cause.Code)
	m.Headers["gest-error"] = strings.ToValidUTF8(strings.NewReplacer("\r", " ", "\n", " ").Replace(cause.Message), "?")
	if err := c.cfg.Driver.Publish(ctx, m); err != nil {
		log.Error("dead letter not published, event will be delivered again", "publish_error", err)
		return Verdict{Retry: true, Delay: s.Backoff(d.Attempt)}
	}
	log.Error("event moved to dead letters", "dead_letter", s.DeadLetter)
	return Verdict{}
}
