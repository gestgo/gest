// Package service holds the greeter.
package service

import (
	"context"

	pb "grpc-greeter/proto/hello/v1"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/extension/grpc"
)

// GreeterController greets over gRPC and HTTP.
type GreeterController struct {
	gest.Controller `path:"/hello"`
}

// NewGreeterController creates the controller.
func NewGreeterController() *GreeterController { return &GreeterController{} }

// APIKeyGuard reads gRPC metadata and HTTP headers alike.
var APIKeyGuard = gest.GuardFunc(func(ec *gest.ExecutionContext) (bool, error) {
	if ec.Header("X-Api-Key") != "demo" {
		return false, gest.Unauthorized("missing or wrong X-Api-Key")
	}
	return true, nil
})

func greet(name string) string { return "Hello, " + name + "!" }

// SayHello implements hello.v1.GreeterService/SayHello.
func (c *GreeterController) SayHello() gest.Route {
	return grpc.Unary("/hello.v1.GreeterService/SayHello", func(_ context.Context, in *pb.SayHelloRequest) (*pb.SayHelloResponse, error) {
		return &pb.SayHelloResponse{Message: greet(in.GetName())}, nil
	}).Guards(APIKeyGuard)
}

// HelloDTO is the HTTP input.
type HelloDTO struct {
	Name string `param:"name" validate:"required"`
}

// Hello handles GET /hello/{name}.
func (c *GreeterController) Hello() gest.Route {
	return gest.Get("/{name}", func(_ context.Context, in HelloDTO) (map[string]string, error) {
		return map[string]string{"message": greet(in.Name)}, nil
	}).Guards(APIKeyGuard)
}
