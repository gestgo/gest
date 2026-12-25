package grpc_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	hpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/gesttest"
	gestgrpc "github.com/gestgo/gest/package/extension/grpc"
)

var quiet = gest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))

// The standard health service stands in for a generated one.
func route(h func(context.Context, string) (string, error)) gest.Route {
	return gestgrpc.Unary(hpb.Health_Check_FullMethodName, func(ctx context.Context, in *hpb.HealthCheckRequest) (*hpb.HealthCheckResponse, error) {
		if _, err := h(ctx, in.Service); err != nil {
			return nil, err
		}
		return &hpb.HealthCheckResponse{Status: hpb.HealthCheckResponse_SERVING}, nil
	}).Pipes(gest.PipeFunc(func(_ *gest.ExecutionContext, in any) error {
		if in.(*hpb.HealthCheckRequest).Service == "" {
			return gest.BadInput("service is required")
		}
		return nil
	}))
}

func TestConformance(t *testing.T) {
	for name, opts := range map[string][]grpc.ServerOption{
		"plain": nil,
		"with interceptor": {grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
			return next(ctx, req)
		})},
	} {
		t.Run(name, func(t *testing.T) {
			s := gestgrpc.New(gestgrpc.Config{Host: "127.0.0.1", AllowMissing: true, Options: opts})
			gesttest.TestTransport(t, gesttest.Conformance{
				Modules: []*gest.Module{gest.NewModule("grpc", gest.Transports(func() *gestgrpc.Server { return s }))},
				Route:   route,
				Call: func(t testing.TB, role, name string) (string, gest.Code) {
					cc, err := grpc.NewClient(s.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
					if err != nil {
						t.Error(err)
						return "", ""
					}
					defer cc.Close()
					_, err = hpb.NewHealthClient(cc).Check(metadata.AppendToOutgoingContext(context.Background(), "x-role", role), &hpb.HealthCheckRequest{Service: name})
					if strings.Contains(status.Convert(err).Message(), "hunter2") {
						t.Error("internal error leaked")
					}
					code, known := map[codes.Code]gest.Code{codes.OK: "", codes.PermissionDenied: gest.CodeForbidden, codes.InvalidArgument: gest.CodeBadInput,
						codes.NotFound: gest.CodeNotFound, codes.Internal: gest.CodeInternal}[status.Code(err)]
					if !known {
						t.Errorf("unexpected status %v", err)
					}
					return "hello " + name, code
				},
			})
		})
	}
}

type controller struct {
	gest.Controller
	r gest.Route
}

func (c *controller) Handle() gest.Route { return c.r }

func TestMountErrors(t *testing.T) {
	ok := func(context.Context, string) (string, error) { return "", nil }
	empty := func(context.Context, *emptypb.Empty) (*emptypb.Empty, error) { return nil, nil }
	for want, tc := range map[string]struct {
		r   gest.Route
		cfg gestgrpc.Config
	}{
		"no route handles method":         {route(ok), gestgrpc.Config{}},
		"unknown protobuf service":        {gestgrpc.Unary("/nope.Service/X", empty), gestgrpc.Config{}},
		`has no method "Nope"`:            {gestgrpc.Unary("/grpc.health.v1.Health/Nope", empty), gestgrpc.Config{}},
		"with grpc.ServerStream":          {gestgrpc.Unary(hpb.Health_Watch_FullMethodName, empty), gestgrpc.Config{}},
		"handler uses message google.pro": {gestgrpc.Unary(hpb.Health_Check_FullMethodName, empty), gestgrpc.Config{}},
		"not a full method name":          {gestgrpc.Unary("Check", empty), gestgrpc.Config{}},
	} {
		err := gest.New(gest.NewModule("m", gest.Imports(gestgrpc.Module(tc.cfg)), gest.Controllers(func() *controller { return &controller{r: tc.r} })), quiet).Err()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
}

func TestPortInUseAndRegister(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var registered atomic.Bool
	app := gest.New(gest.NewModule("m", gest.Imports(gestgrpc.Module(gestgrpc.Config{Host: "127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port,
		Reflection: true, Register: func(grpc.ServiceRegistrar) { registered.Store(true) }}))), quiet)
	if err := app.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "address already in use") {
		t.Errorf("err = %v", err)
	}
	if !registered.Load() {
		t.Error("Register was not called")
	}
}
