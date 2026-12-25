package msg

import (
	"context"
	"log/slog"
	"time"
)

// Message is one message as drivers see it. Header names are lower case.
type Message struct {
	ID      string
	Subject string
	// Key orders messages on brokers that partition, such as Kafka.
	Key     string
	Time    time.Time
	Headers map[string]string
	Data    []byte
	// Ephemeral messages need not be stored.
	Ephemeral bool
}

// Delivery is one attempt at handling an event. Attempt starts at 1.
type Delivery struct {
	Message
	Attempt int
}

// Verdict tells the driver what to do with a delivery.
type Verdict struct {
	Retry bool
	Delay time.Duration
}

// Subscription describes a consumer. Every group receives each event once;
// the members of a group share the work.
type Subscription struct {
	Subject     string
	Group       string
	Concurrency int
	Ephemeral   bool
	// MaxAttempts and Backoff allow drivers to prepare retry queues.
	MaxAttempts int
	Backoff     func(attempt int) time.Duration
	DeadLetter  string
}

// Capabilities lists what a broker can do. Routes that need more are refused
// at start-up.
type Capabilities struct {
	Requests        bool
	DurableEvents   bool
	EphemeralEvents bool
	// Groups is false when every instance receives every event.
	Groups bool
}

// Driver connects a broker. Durable events must be delivered at least once: a
// delivery is acknowledged only after its handler returned.
type Driver interface {
	Capabilities() Capabilities
	Connect(ctx context.Context, log *slog.Logger) error
	Publish(ctx context.Context, m Message) error
	// Request fails with gest.CodeUnavailable when nobody serves the subject
	// and gest.CodeTimeout when ctx ends.
	Request(ctx context.Context, m Message) (Message, error)
	SubscribeEvents(ctx context.Context, s Subscription, h func(context.Context, Delivery) Verdict) error
	ServeRequests(ctx context.Context, s Subscription, h func(context.Context, Message) Message) error
	// StopReceiving waits until running handlers returned and their
	// acknowledgements and replies were sent. Publishing keeps working.
	StopReceiving(ctx context.Context) error
	Close(ctx context.Context) error
}
