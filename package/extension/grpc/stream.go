package grpc

import (
	"context"
	"errors"
	"io"
	"reflect"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/gestgo/gest/package/core/gest"
)

// Sender sends messages to the client. It must not be used after the handler
// returns, nor by several goroutines at once.
type Sender[T proto.Message] struct {
	ctx    context.Context
	stream grpc.ServerStream
}

// Send sends one message.
func (s Sender[T]) Send(m T) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	return s.fail(s.stream.SendMsg(m))
}

func (s Sender[T]) fail(err error) error {
	if err == nil {
		return nil
	}
	if ctxErr := s.ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return gest.Unavailable("the stream broke").Wrap(err)
}

// Receiver receives messages from the client. It must not be used after the
// handler returns, nor by several goroutines at once. Pipes and `validate`
// tags do not apply to its messages.
type Receiver[T proto.Message] struct {
	ctx    context.Context
	stream grpc.ServerStream
}

// Recv returns the next message, or io.EOF once the client has sent them all.
func (r Receiver[T]) Recv() (T, error) {
	var zero T
	m := reflect.New(reflect.TypeFor[T]().Elem()).Interface().(T)
	got := make(chan error, 1)
	// RecvMsg does not know the context of the handler, which may have a
	// timeout. An abandoned call ends when the handler returns.
	go func() { got <- r.stream.RecvMsg(m) }()
	select {
	case <-r.ctx.Done():
		return zero, r.ctx.Err()
	case err := <-got:
		switch {
		case err == nil:
			return m, nil
		case errors.Is(err, io.EOF):
			return zero, io.EOF
		case r.ctx.Err() != nil:
			return zero, r.ctx.Err()
		case status.Code(err) == codes.Internal || status.Code(err) == codes.ResourceExhausted:
			return zero, gest.BadInput("malformed or oversized message").Wrap(err)
		}
		return zero, gest.Unavailable("the stream broke").Wrap(err)
	}
}

type (
	shapeKey  struct{}
	streamKey struct{}
	shape     struct {
		in, out        reflect.Type
		client, server bool
	}
)

func shapeOf(r *gest.Route) shape {
	if s, ok := r.Value(shapeKey{}).(shape); ok {
		return s
	}
	return shape{in: r.In(), out: r.Out()}
}

func constructor(client, server bool) string {
	switch {
	case client && server:
		return "BidiStream"
	case client:
		return "ClientStream"
	case server:
		return "ServerStream"
	}
	return "Unary"
}

func shaped[In, Out proto.Message](r gest.Route, client, server bool) gest.Route {
	return r.With(gest.Meta(shapeKey{}, shape{reflect.TypeFor[In](), reflect.TypeFor[Out](), client, server}))
}

func streamFrom(ctx context.Context) (grpc.ServerStream, error) {
	s, ok := ctx.Value(streamKey{}).(grpc.ServerStream)
	if !ok {
		return nil, errors.New("grpc: streaming handlers need a real gRPC call")
	}
	return s, nil
}

// ServerStream declares a method that answers one message with many.
func ServerStream[In, Out proto.Message](fullMethod string, fn func(context.Context, In, Sender[Out]) error) gest.Route {
	return shaped[In, Out](gest.NewRoute(gest.KindGRPC, "", fullMethod, func(ctx context.Context, in In) (gest.Empty, error) {
		s, err := streamFrom(ctx)
		if err != nil {
			return gest.Empty{}, err
		}
		return gest.Empty{}, fn(ctx, in, Sender[Out]{ctx, s})
	}), false, true)
}

// ClientStream declares a method that answers many messages with one.
func ClientStream[In, Out proto.Message](fullMethod string, fn func(context.Context, Receiver[In]) (Out, error)) gest.Route {
	return shaped[In, Out](gest.NewRoute(gest.KindGRPC, "", fullMethod, func(ctx context.Context, _ gest.Empty) (Out, error) {
		s, err := streamFrom(ctx)
		if err != nil {
			var zero Out
			return zero, err
		}
		return fn(ctx, Receiver[In]{ctx, s})
	}), true, false)
}

// BidiStream declares a method where both sides send many messages.
func BidiStream[In, Out proto.Message](fullMethod string, fn func(context.Context, Receiver[In], Sender[Out]) error) gest.Route {
	return shaped[In, Out](gest.NewRoute(gest.KindGRPC, "", fullMethod, func(ctx context.Context, _ gest.Empty) (gest.Empty, error) {
		s, err := streamFrom(ctx)
		if err != nil {
			return gest.Empty{}, err
		}
		return gest.Empty{}, fn(ctx, Receiver[In]{ctx, s}, Sender[Out]{ctx, s})
	}), true, true)
}

func (s *Server) streamHandler(r *gest.Route, sh shape) grpc.StreamHandler {
	return func(_ any, stream grpc.ServerStream) error {
		ctx, cancel := context.WithCancel(context.WithValue(stream.Context(), streamKey{}, stream))
		defer cancel()
		defer context.AfterFunc(s.streams, cancel)()
		decode := stream.RecvMsg
		if sh.client {
			decode = func(any) error { return nil } // the handler receives
		}
		out, err := s.execute(ctx, r, decode)
		switch {
		case err != nil && s.streams.Err() != nil:
			return status.Error(codes.Unavailable, "shutting down")
		case err != nil:
			return err
		case sh.server:
			return nil
		}
		return stream.SendMsg(out)
	}
}
