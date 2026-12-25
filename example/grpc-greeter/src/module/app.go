// Package module assembles the application.
package module

import (
	"grpc-greeter/src/service"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/extension/echo"
	"github.com/gestgo/gest/package/extension/grpc"
)

// App returns the root module. Port 0 picks a free port.
func App(grpcPort, httpPort int) *gest.Module {
	return gest.NewModule("app",
		gest.Imports(
			grpc.Module(grpc.Config{Port: grpcPort, Reflection: true}),
			echo.Module(echo.Config{Port: httpPort}),
		),
		gest.Controllers(service.NewGreeterController),
	)
}
