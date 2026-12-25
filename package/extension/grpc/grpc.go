// Package grpc serves gest routes as gRPC methods.
package grpc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/gestgo/gest/package/core/gest"
)

// Unary declares the handler of a unary method. fullMethod is the generated
// constant, for example pb.UserService_Create_FullMethodName.
func Unary[In, Out proto.Message](fullMethod string, fn func(context.Context, In) (Out, error)) gest.Route {
	return gest.NewRoute(gest.KindGRPC, "", fullMethod, fn)
}

// Config configures the gRPC server.
type Config struct {
	Host string
	// Port to listen on. 0 picks a free port; see Server.Addr.
	Port int
	// Options are passed to grpc.NewServer, for example TLS credentials.
	Options []grpc.ServerOption
	// Reflection enables server reflection for tools such as grpcurl.
	Reflection bool
	// AllowMissing permits services with unimplemented methods.
	AllowMissing bool
	// StreamGrace is how long streams may continue once shutdown begins. After
	// that their contexts are cancelled. The default is 5 seconds.
	StreamGrace time.Duration
	// Register adds services implemented without gest routes.
	Register func(grpc.ServiceRegistrar)
}

// Module serves the application's gRPC routes.
func Module(cfg Config) *gest.Module { return ModuleFrom(gest.Value(cfg)) }

// ModuleFrom is Module with a Config built from injected dependencies.
func ModuleFrom(ctor any, imports ...*gest.Module) *gest.Module {
	return gest.NewModule("grpc", gest.Global(), gest.Imports(imports...),
		gest.Providers(ctor), gest.Transports(New), gest.Exports[*Server]())
}

// Server is the gRPC transport.
type Server struct {
	cfg Config
	rt  *gest.Runtime
	srv *grpc.Server
	mu  sync.Mutex
	lis net.Listener

	streams       context.Context // cancelled to end streams during shutdown
	cancelStreams context.CancelFunc
}

// New creates the transport. Most applications use Module instead.
func New(cfg Config) *Server {
	if cfg.StreamGrace <= 0 {
		cfg.StreamGrace = 5 * time.Second
	}
	s := &Server{cfg: cfg, srv: grpc.NewServer(cfg.Options...)}
	s.streams, s.cancelStreams = context.WithCancel(context.Background())
	return s
}

// GRPC returns the underlying server.
func (s *Server) GRPC() *grpc.Server { return s.srv }

// Addr returns the bound address, or nil before the application started.
func (s *Server) Addr() net.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lis == nil {
		return nil
	}
	return s.lis.Addr()
}

// Kinds implements gest.Transport.
func (s *Server) Kinds() []gest.Kind { return []gest.Kind{gest.KindGRPC} }

// Mount checks the routes against the protobuf descriptors. Generated server
// interfaces are not used, so this replaces the compiler's completeness check.
func (s *Server) Mount(rt *gest.Runtime, routes []*gest.Route) error {
	s.rt = rt
	type service struct {
		desc   protoreflect.ServiceDescriptor
		routes map[protoreflect.Name]*gest.Route
	}
	services := map[string]*service{}
	var order []string
	for _, r := range routes {
		name, method, ok := strings.Cut(strings.TrimPrefix(r.Pattern(), "/"), "/")
		if !ok {
			return fmt.Errorf("%s: %q is not a full method name like /pkg.Service/Method", r.Name(), r.Pattern())
		}
		svc := services[name]
		if svc == nil {
			d, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(name))
			sd, isService := d.(protoreflect.ServiceDescriptor)
			if err != nil || !isService {
				return fmt.Errorf("%s: unknown protobuf service %q", r.Name(), name)
			}
			svc = &service{desc: sd, routes: map[protoreflect.Name]*gest.Route{}}
			services[name] = svc
			order = append(order, name)
		}
		md := svc.desc.Methods().ByName(protoreflect.Name(method))
		if md == nil {
			return fmt.Errorf("%s: service %s has no method %q", r.Name(), name, method)
		}
		sh := shapeOf(r)
		if want := constructor(md.IsStreamingClient(), md.IsStreamingServer()); constructor(sh.client, sh.server) != want {
			return fmt.Errorf("%s: declare %s with grpc.%s", r.Name(), r.Pattern(), want)
		}
		if err := errors.Join(sameMessage(sh.in, md.Input()), sameMessage(sh.out, md.Output())); err != nil {
			return fmt.Errorf("%s: %w", r.Name(), err)
		}
		svc.routes[md.Name()] = r
	}
	for _, name := range order {
		svc := services[name]
		sd := &grpc.ServiceDesc{ServiceName: name, Metadata: svc.desc.ParentFile().Path()}
		for i := range svc.desc.Methods().Len() {
			m := svc.desc.Methods().Get(i)
			if r := svc.routes[m.Name()]; r != nil {
				if sh := shapeOf(r); sh.client || sh.server {
					sd.Streams = append(sd.Streams, grpc.StreamDesc{StreamName: string(m.Name()), Handler: s.streamHandler(r, sh),
						ClientStreams: sh.client, ServerStreams: sh.server})
					continue
				}
				sd.Methods = append(sd.Methods, grpc.MethodDesc{MethodName: string(m.Name()), Handler: s.handler(r)})
			} else if !s.cfg.AllowMissing {
				return fmt.Errorf("service %s: no route handles method %s; set AllowMissing if that is intended", name, m.Name())
			}
		}
		s.srv.RegisterService(sd, nil)
	}
	if s.cfg.Register != nil {
		s.cfg.Register(s.srv)
	}
	if s.cfg.Reflection {
		reflection.Register(s.srv)
	}
	return nil
}

func sameMessage(t reflect.Type, want protoreflect.MessageDescriptor) error {
	if t.Kind() != reflect.Pointer {
		return fmt.Errorf("handler must use *%s, not %s", want.Name(), t)
	}
	if got := reflect.New(t.Elem()).Interface().(proto.Message).ProtoReflect().Descriptor().FullName(); got != want.FullName() {
		return fmt.Errorf("handler uses message %s where the method declares %s", got, want.FullName())
	}
	return nil
}

func (s *Server) handler(r *gest.Route) grpc.MethodHandler {
	return func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
		if interceptor == nil {
			return s.execute(ctx, r, dec)
		}
		req := reflect.New(r.In().Elem()).Interface().(proto.Message)
		if err := dec(req); err != nil {
			return nil, err
		}
		return interceptor(ctx, req, &grpc.UnaryServerInfo{FullMethod: r.Pattern()}, func(ctx context.Context, req any) (any, error) {
			return s.execute(ctx, r, func(into any) error {
				proto.Merge(into.(proto.Message), req.(proto.Message))
				return nil
			})
		})
	}
}

func (s *Server) execute(ctx context.Context, r *gest.Route, dec func(any) error) (any, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	out, err := s.rt.Execute(ctx, r, gest.Input{Decode: dec, Raw: md, Header: func(k string) string {
		if v := md.Get(k); len(v) > 0 {
			return v[0]
		}
		return ""
	}})
	if err != nil {
		return nil, toStatus(gest.AsError(err))
	}
	return out, nil
}

var grpcCodes = map[gest.Code]codes.Code{
	gest.CodeBadInput:        codes.InvalidArgument,
	gest.CodeUnauthorized:    codes.Unauthenticated,
	gest.CodeForbidden:       codes.PermissionDenied,
	gest.CodeNotFound:        codes.NotFound,
	gest.CodeConflict:        codes.AlreadyExists,
	gest.CodeTooManyRequests: codes.ResourceExhausted,
	gest.CodeUnavailable:     codes.Unavailable,
	gest.CodeTimeout:         codes.DeadlineExceeded,
	gest.CodeInternal:        codes.Internal,
}

func toStatus(e *gest.Error) error {
	code, ok := grpcCodes[e.Code]
	if !ok {
		code = codes.Internal
	}
	msg := e.Message
	if fields, ok := e.Details.([]gest.FieldError); ok {
		for _, f := range fields {
			msg += "; " + f.Message
		}
	}
	return status.Error(code, msg)
}

// Start implements gest.Transport.
func (s *Server) Start(ctx context.Context) error {
	addr := net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port))
	lis, err := new(net.ListenConfig).Listen(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	s.mu.Lock()
	s.lis = lis
	s.mu.Unlock()
	go func() {
		if err := s.srv.Serve(lis); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			s.rt.Fail(fmt.Errorf("grpc server on %s: %w", addr, err))
		}
	}()
	return nil
}

// Stop implements gest.Transport.
func (s *Server) Stop(ctx context.Context) error {
	done := make(chan struct{})
	go func() { s.srv.GracefulStop(); close(done) }()
	defer s.cancelStreams()
	select {
	case <-done:
		return nil
	case <-time.After(s.cfg.StreamGrace):
		s.cancelStreams()
	case <-ctx.Done():
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		s.srv.Stop()
		return fmt.Errorf("grpc: calls were still running: %w", ctx.Err())
	}
}
