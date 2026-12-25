// Package gest is a NestJS-style application framework for Go.
//
// An application is a tree of modules. A module declares providers (plain
// constructors) and controllers. A controller is a struct whose methods return
// a Route; every transport (HTTP, gRPC, messages, events, cron, jobs, MCP,
// WebSocket) uses the same Route type and the same request pipeline:
//
//	Guards -> Interceptors -> Pipes -> Validation -> Handler
//	any error or panic     -> Exception filters
package gest
