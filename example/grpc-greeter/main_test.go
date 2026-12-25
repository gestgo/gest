package main

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	pb "grpc-greeter/proto/hello/v1"
	"grpc-greeter/src/module"

	"go.uber.org/fx"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/gesttest"
	"github.com/gestgo/gest/package/extension/echo"
	gestgrpc "github.com/gestgo/gest/package/extension/grpc"
)

func TestGreeter(t *testing.T) {
	var g *gestgrpc.Server
	var h *echo.Server
	gesttest.Start(t, module.App(0, 0), gest.WithFx(fx.Populate(&g, &h)))

	conn, err := grpc.NewClient(g.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	c, in := pb.NewGreeterServiceClient(conn), &pb.SayHelloRequest{Name: "An"}
	if _, err := c.SayHello(context.Background(), in); status.Code(err) != codes.Unauthenticated {
		t.Errorf("err = %v", err)
	}
	res, err := c.SayHello(metadata.AppendToOutgoingContext(context.Background(), "x-api-key", "demo"), in)
	if err != nil || res.GetMessage() != "Hello, An!" {
		t.Errorf("%v %v", res, err)
	}

	for key, want := range map[string]int{"": 401, "demo": 200} {
		req, _ := http.NewRequest("GET", fmt.Sprintf("http://%s/hello/An", h.Addr()), nil)
		req.Header.Set("X-Api-Key", key)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("status = %d, want %d", res.StatusCode, want)
		}
	}
}
