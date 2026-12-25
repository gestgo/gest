# gest

A backend framework for Go in the style of NestJS: modules, dependency injection and one request pipeline for every transport. It is built on [Uber Fx](https://github.com/uber-go/fx).

> **Status:** pre-release. The API described here is not published yet and may still change. Requires Go 1.26 or later.

## Start

```sh
git clone https://github.com/gestgo/gest
(cd gest/cmd/gest && go install .)

gest new github.com/me/shop --local ./gest   # --local until the modules are published
cd shop
gest g resource order                        # CRUD API with validation and tests
go run .                                     # http://localhost:8080/docs
```

## A controller

```go
type UserController struct {
	gest.Controller `path:"/users"`
	users *UserService
}

func NewUserController(s *UserService) *UserController { return &UserController{users: s} }

// Each method that returns a gest.Route is a route. The input is decoded and
// validated before it reaches the service.
func (c *UserController) Create() gest.Route {
	return gest.Post("", c.users.Create).Guards(AdminOnly)
}

var UserModule = gest.NewModule("user",
	gest.Providers(NewUserService),
	gest.Controllers(NewUserController),
)

func main() {
	gest.New(gest.NewModule("app", gest.Imports(
		UserModule,
		echo.Module(echo.Config{Port: 8080}),
	))).MustRun()
}
```

Guards, interceptors, pipes and filters do not know which transport a call came from, so `AdminOnly` also protects gRPC methods, message handlers and MCP tools.

## Coming from NestJS

| NestJS | gest |
|---|---|
| `@Module({imports, providers, controllers, exports})` | `gest.NewModule(name, gest.Imports, gest.Providers, gest.Controllers, gest.Exports)` |
| `@Controller('/users')` | struct embedding `gest.Controller` with a `path` tag |
| `@Get()`, `@Post()` | `gest.Get`, `gest.Post` |
| `@UseGuards()`, `@UseInterceptors()`, `@UsePipes()`, `@UseFilters()` | `.Guards()`, `.Interceptors()`, `.Pipes()`, `.Filters()` |
| `HttpException` | `gest.NotFound`, `gest.BadInput`, … |
| `@GrpcMethod()`, `@GrpcStreamMethod()` | `grpc.Unary`, `grpc.ServerStream`, `grpc.ClientStream`, `grpc.BidiStream` |
| `@MessagePattern()`, `@EventPattern()` | `msg.Request`, `msg.Event` |
| `@OnEvent()` | `event.On` |
| `@Cron()` | `schedule.Cron` |
| `@Processor()` | `queue.Process` |
| `@SubscribeMessage()` | `ws.On` |
| `Test.createTestingModule()` | `gesttest.New` |
| `@Query()`, `@Mutation()`, `@ResolveField()` | `graphql.Query`, `graphql.Mutation`, `graphql.Field` |
| `@CommandHandler()`, `@QueryHandler()` | `cqrs.OnCommand`, `cqrs.OnQuery` |
| `@nestjs/swagger` | `openapi.Module` |
| `nest new`, `nest generate` | `gest new`, `gest generate` |

## Modules

Each directory is a separate Go module below `github.com/gestgo/gest/package/`, so you only download what you use.

| Module | Purpose |
|---|---|
| `core/gest` | Modules, controllers, pipeline, errors, life cycle, testing (`gesttest`) |
| `extension/echo` | HTTP |
| `extension/grpc` | gRPC, unary and streaming |
| `extension/graphql` | GraphQL, with the schema derived from Go types; no subscriptions |
| `extension/cqrs` | Command and query handlers inside the process |
| `extension/openapi` | OpenAPI 3.1 document and Swagger UI, derived from the routes |
| `extension/ws` | WebSocket |
| `extension/mcp` | MCP tools for AI agents, over stdio or Streamable HTTP |
| `extension/event` | Events inside the process |
| `extension/schedule` | Cron and intervals |
| `extension/queue` | Background jobs in Redis |
| `extension/msg` | Requests and events through a broker. `nats` is the supported driver; `rabbitmq`, `kafka` (events only) and `redis` (not stored) are experimental |
| `core/repository`, `technique/gorm`, `technique/mongo` | Generic repositories |
| `technique/cache` | Typed cache in memory or Redis |
| `technique/storage` | Files on disk or in S3 |
| `technique/health` | `/health/live` and `/health/ready` |
| `technique/i18n` | Translations |
| `common/config`, `common/log`, `common/version` | Configuration, logging, build information |
| `common/query-builder` | Safe filters from clients, for GORM and MongoDB |

## Examples

- [example/shop](example/shop): one service over HTTP, GraphQL, WebSocket and MCP, with events, a schedule, health checks and tests
- [example/grpc-greeter](example/grpc-greeter): the same guard over gRPC and HTTP
- [example/mcp-filesystem](example/mcp-filesystem): an MCP server over stdio

## Development

```sh
task setup   # tools and git hooks
task check   # vet, lint and test every module
```

Set `GEST_RABBITMQ_URL` and `GEST_MONGO_URL` to run the tests that need those servers; they are skipped otherwise.

## License

[MIT](LICENSE)
