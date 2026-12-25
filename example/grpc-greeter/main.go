// Command grpc-greeter answers the same greeting over gRPC and HTTP.
package main

import (
	"grpc-greeter/src/module"

	"github.com/gestgo/gest/package/core/gest"
)

func main() { gest.New(module.App(50051, 8080)).MustRun() }
