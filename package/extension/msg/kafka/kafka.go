// Package kafka is the Kafka driver of the msg package. It carries durable
// events only: a subject is a topic, and a group is a consumer group.
//
// Events of one partition are handled one at a time, in order. A failing event
// therefore holds back its partition while it is retried; keep msg.Backoff
// short. If all attempts take longer than RebalanceTimeout, Kafka gives the
// partition to another instance and the event is handled again there.
package kafka

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/extension/msg"
)

// Topic is a topic created on connect when it does not exist.
type Topic struct {
	Name string
	// Partitions and Replication default to the broker's settings.
	Partitions  int32
	Replication int16
}

// Config configures the connection.
type Config struct {
	Brokers []string
	Topics  []Topic
	// Options are passed to every client, for example SASL and TLS settings.
	Options []kgo.Opt
	// RebalanceTimeout bounds how long handlers may hold their partitions when
	// the group changes. The default is one minute.
	RebalanceTimeout time.Duration
}

// Driver implements msg.Driver.
type Driver struct {
	cfg      Config
	log      *slog.Logger
	producer *kgo.Client

	mu        sync.Mutex
	consumers []*kgo.Client
	loops     sync.WaitGroup
	poll      context.Context // ends when receiving stops
	stopPoll  context.CancelFunc
	ctx       context.Context // ends when the driver closes
	cancel    context.CancelFunc
}

// New creates a driver.
func New(cfg Config) *Driver {
	if cfg.RebalanceTimeout <= 0 {
		cfg.RebalanceTimeout = time.Minute
	}
	d := &Driver{cfg: cfg}
	d.ctx, d.cancel = context.WithCancel(context.Background())
	d.poll, d.stopPoll = context.WithCancel(d.ctx)
	return d
}

// Capabilities implements msg.Driver.
func (*Driver) Capabilities() msg.Capabilities {
	return msg.Capabilities{DurableEvents: true, Groups: true}
}

func (d *Driver) client(opts ...kgo.Opt) (*kgo.Client, error) {
	return kgo.NewClient(append(append([]kgo.Opt{kgo.SeedBrokers(d.cfg.Brokers...)}, d.cfg.Options...), opts...)...)
}

// Connect implements msg.Driver.
func (d *Driver) Connect(ctx context.Context, log *slog.Logger) error {
	c, err := d.client()
	if err != nil {
		return err
	}
	if err := c.Ping(ctx); err != nil {
		c.Close()
		return err
	}
	for _, t := range d.cfg.Topics {
		partitions, replication := t.Partitions, t.Replication
		if partitions == 0 {
			partitions = -1
		}
		if replication == 0 {
			replication = -1
		}
		res, err := kadm.NewClient(c).CreateTopic(ctx, partitions, replication, nil, t.Name)
		if err == nil {
			err = res.Err
		}
		if err != nil && !errors.Is(err, kerr.TopicAlreadyExists) {
			c.Close()
			return fmt.Errorf("create topic %s: %w", t.Name, err)
		}
	}
	d.log, d.producer = log, c
	return nil
}

const (
	headerID   = "gest-id"
	headerTime = "gest-time"
)

// Publish implements msg.Driver.
func (d *Driver) Publish(ctx context.Context, m msg.Message) error {
	r := &kgo.Record{Topic: m.Subject, Value: m.Data, Headers: []kgo.RecordHeader{
		{Key: headerID, Value: []byte(m.ID)}, {Key: headerTime, Value: []byte(m.Time.Format(time.RFC3339Nano))},
	}}
	if m.Key != "" {
		r.Key = []byte(m.Key)
	}
	for k, v := range m.Headers {
		r.Headers = append(r.Headers, kgo.RecordHeader{Key: k, Value: []byte(v)})
	}
	return d.producer.ProduceSync(ctx, r).FirstErr()
}

func decode(r *kgo.Record) msg.Message {
	m := msg.Message{Subject: r.Topic, Key: string(r.Key), Time: r.Timestamp, Data: r.Value, Headers: map[string]string{},
		ID: fmt.Sprintf("%s/%d/%d", r.Topic, r.Partition, r.Offset)} // for producers that do not use gest
	for _, h := range r.Headers {
		switch k := strings.ToLower(h.Key); k {
		case headerID:
			m.ID = string(h.Value)
		case headerTime:
			if t, err := time.Parse(time.RFC3339Nano, string(h.Value)); err == nil {
				m.Time = t
			}
		default:
			m.Headers[k] = string(h.Value)
		}
	}
	return m
}

// Request implements msg.Driver.
func (*Driver) Request(context.Context, msg.Message) (msg.Message, error) {
	return msg.Message{}, gest.NewError(gest.CodeInternal, "kafka does not support requests")
}

// ServeRequests implements msg.Driver.
func (*Driver) ServeRequests(context.Context, msg.Subscription, func(context.Context, msg.Message) msg.Message) error {
	return errors.New("kafka does not support requests")
}

// SubscribeEvents implements msg.Driver. A new group starts at the oldest
// event that the topic still holds.
func (d *Driver) SubscribeEvents(ctx context.Context, s msg.Subscription, h func(context.Context, msg.Delivery) msg.Verdict) error {
	topics := []string{s.Subject}
	if s.DeadLetter != "" {
		topics = append(topics, s.DeadLetter)
	}
	if err := d.awaitTopics(ctx, topics); err != nil {
		return err
	}
	c, err := d.client(
		kgo.ConsumerGroup(s.Group),
		kgo.ConsumeTopics(s.Subject),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(), // partitions stay ours until committed
		kgo.RebalanceTimeout(d.cfg.RebalanceTimeout),
	)
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.consumers = append(d.consumers, c)
	d.mu.Unlock()
	d.loops.Add(1)
	go func() { defer d.loops.Done(); d.consume(c, s, h) }()
	return nil
}

// awaitTopics checks that topics are usable. Brokers learn of a topic some time
// after it was created, so those of Config.Topics get a moment to appear.
func (d *Driver) awaitTopics(ctx context.Context, topics []string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		found, err := kadm.NewClient(d.producer).ListTopics(ctx, topics...)
		if err != nil {
			return err
		}
		wait := false
		for _, t := range topics {
			err := found[t].Err
			if err == nil && found.Has(t) {
				continue
			}
			created := slices.ContainsFunc(d.cfg.Topics, func(c Topic) bool { return c.Name == t })
			if !created || err != nil && !kerr.IsRetriable(err) {
				return fmt.Errorf("topic %q is not usable; create it or add it to Config.Topics: %w", t, err)
			}
			wait = true
		}
		if !wait {
			return nil
		}
		select {
		case <-time.After(50 * time.Millisecond):
		case <-ctx.Done():
			return fmt.Errorf("topics %v did not become usable: %w", topics, ctx.Err())
		}
	}
}

func (d *Driver) consume(c *kgo.Client, s msg.Subscription, h func(context.Context, msg.Delivery) msg.Verdict) {
	slots := make(chan struct{}, s.Concurrency)
	for {
		fetches := c.PollRecords(d.poll, 100)
		if d.poll.Err() != nil || fetches.IsClientClosed() {
			c.AllowRebalance()
			return
		}
		fetches.EachError(func(topic string, partition int32, err error) {
			d.log.Error("kafka fetch", "topic", topic, "partition", partition, "error", err)
		})
		var mu sync.Mutex
		var done []*kgo.Record
		var work sync.WaitGroup
		fetches.EachPartition(func(p kgo.FetchTopicPartition) {
			work.Add(1)
			go func() {
				defer work.Done()
				var last *kgo.Record
				for _, r := range p.Records {
					slots <- struct{}{}
					ok := d.handle(r, h)
					<-slots
					if !ok {
						break
					}
					last = r
				}
				if last != nil {
					mu.Lock()
					done = append(done, last)
					mu.Unlock()
				}
			}()
		})
		work.Wait()
		if len(done) > 0 {
			ctx, cancel := context.WithTimeout(d.ctx, 10*time.Second)
			if err := c.CommitRecords(ctx, done...); err != nil {
				d.log.Error("kafka commit failed, events will be delivered again", "topic", s.Subject, "error", err)
			}
			cancel()
		}
		c.AllowRebalance()
		if d.poll.Err() != nil {
			return
		}
	}
}

// handle returns false when receiving stopped before the event was settled.
func (d *Driver) handle(r *kgo.Record, h func(context.Context, msg.Delivery) msg.Verdict) bool {
	for attempt := 1; ; attempt++ {
		if d.poll.Err() != nil {
			return false
		}
		v := h(d.ctx, msg.Delivery{Message: decode(r), Attempt: attempt})
		if !v.Retry {
			return true
		}
		select {
		case <-time.After(v.Delay):
		case <-d.poll.Done():
			return false
		}
	}
}

// StopReceiving implements msg.Driver.
func (d *Driver) StopReceiving(ctx context.Context) error {
	d.stopPoll()
	done := make(chan struct{})
	go func() { d.loops.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		return fmt.Errorf("kafka: handlers were still running: %w", ctx.Err())
	}
	d.closeConsumers()
	return nil
}

func (d *Driver) closeConsumers() {
	d.mu.Lock()
	consumers := d.consumers
	d.consumers = nil
	d.mu.Unlock()
	for _, c := range consumers {
		c.CloseAllowingRebalance()
	}
}

// Close implements msg.Driver.
func (d *Driver) Close(context.Context) error {
	d.cancel()
	d.closeConsumers()
	if d.producer != nil {
		d.producer.Close()
	}
	return nil
}
