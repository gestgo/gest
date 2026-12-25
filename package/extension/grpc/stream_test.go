package grpc_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	pb "google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/gestgo/gest/package/core/gest"
	gestgrpc "github.com/gestgo/gest/package/extension/grpc"
)

type streams struct{ gest.Controller }

var guard = gest.GuardFunc(func(ec *gest.ExecutionContext) (bool, error) { return ec.Header("x-role") == "admin", nil })

func reply(n int32) *pb.StreamingOutputCallResponse {
	return &pb.StreamingOutputCallResponse{Payload: &pb.Payload{Body: make([]byte, n)}}
}

func (*streams) Out() gest.Route {
	return gestgrpc.ServerStream(pb.TestService_StreamingOutputCall_FullMethodName,
		func(ctx context.Context, in *pb.StreamingOutputCallRequest, out gestgrpc.Sender[*pb.StreamingOutputCallResponse]) error {
			for _, p := range in.ResponseParameters {
				if err := out.Send(reply(p.Size)); err != nil {
					return err
				}
			}
			if len(in.ResponseParameters) == 0 { // stay open, like a subscription
				_ = out.Send(reply(0))
				<-ctx.Done()
				return ctx.Err()
			}
			return gest.NotFound("no more")
		}).Guards(guard)
}

func (*streams) In() gest.Route {
	return gestgrpc.ClientStream(pb.TestService_StreamingInputCall_FullMethodName,
		func(_ context.Context, in gestgrpc.Receiver[*pb.StreamingInputCallRequest]) (*pb.StreamingInputCallResponse, error) {
			total := 0
			for {
				m, err := in.Recv()
				if errors.Is(err, io.EOF) {
					return &pb.StreamingInputCallResponse{AggregatedPayloadSize: int32(total)}, nil
				}
				if err != nil {
					return nil, err
				}
				total += len(m.GetPayload().GetBody())
			}
		})
}

func (*streams) Both() gest.Route {
	return gestgrpc.BidiStream(pb.TestService_FullDuplexCall_FullMethodName,
		func(_ context.Context, in gestgrpc.Receiver[*pb.StreamingOutputCallRequest], out gestgrpc.Sender[*pb.StreamingOutputCallResponse]) error {
			for {
				m, err := in.Recv()
				if errors.Is(err, io.EOF) {
					return nil
				}
				if err != nil {
					return err
				}
				if err := out.Send(reply(int32(len(m.GetPayload().GetBody())))); err != nil {
					return err
				}
			}
		})
}

func TestStreams(t *testing.T) {
	s := gestgrpc.New(gestgrpc.Config{Host: "127.0.0.1", AllowMissing: true, StreamGrace: 50 * time.Millisecond})
	app := gest.New(gest.NewModule("m", gest.Transports(func() *gestgrpc.Server { return s }), gest.Controllers(func() *streams { return &streams{} })), quiet)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	cc, err := grpc.NewClient(s.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	c, admin := pb.NewTestServiceClient(cc), metadata.AppendToOutgoingContext(ctx, "x-role", "admin")

	// Server streaming, ended by an error.
	three := &pb.StreamingOutputCallRequest{ResponseParameters: []*pb.ResponseParameters{{Size: 1}, {Size: 2}, {Size: 3}}}
	out, err := c.StreamingOutputCall(admin, three)
	if err != nil {
		t.Fatal(err)
	}
	for want := 1; want <= 3; want++ {
		if m, err := out.Recv(); err != nil || len(m.Payload.Body) != want {
			t.Errorf("message %d = %v %v", want, m, err)
		}
	}
	if _, err := out.Recv(); status.Code(err) != codes.NotFound {
		t.Errorf("end = %v", err)
	}
	out, _ = c.StreamingOutputCall(ctx, three)
	if _, err := out.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Errorf("guard = %v", err)
	}

	// Client streaming.
	in, err := c.StreamingInputCall(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := in.Send(&pb.StreamingInputCallRequest{Payload: &pb.Payload{Body: make([]byte, 5)}}); err != nil {
			t.Fatal(err)
		}
	}
	if res, err := in.CloseAndRecv(); err != nil || res.AggregatedPayloadSize != 15 {
		t.Errorf("total = %v %v", res, err)
	}

	// Both directions, interleaved. It stays open for the shutdown below.
	both, err := c.FullDuplexCall(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for n := range 3 {
		if err := both.Send(&pb.StreamingOutputCallRequest{Payload: &pb.Payload{Body: make([]byte, n)}}); err != nil {
			t.Fatal(err)
		}
		if m, err := both.Recv(); err != nil || len(m.GetPayload().GetBody()) != n {
			t.Errorf("echo %d = %v %v", n, m, err)
		}
	}

	// Endless streams must not hold up shutdown.
	open, _ := c.StreamingOutputCall(admin, &pb.StreamingOutputCallRequest{})
	if _, err := open.Recv(); err != nil {
		t.Fatal(err)
	}
	begin := time.Now()
	if err := app.Stop(ctx); err != nil || time.Since(begin) > 3*time.Second {
		t.Errorf("stop = %v after %v", err, time.Since(begin))
	}
	_, errOpen := open.Recv()
	_, errBoth := both.Recv()
	if status.Code(errOpen) != codes.Unavailable || status.Code(errBoth) != codes.Unavailable {
		t.Errorf("after stop: %v, %v", errOpen, errBoth)
	}
}
