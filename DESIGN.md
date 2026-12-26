# Gest: Thiết kế tổng thể các transport và module

> Trạng thái: đã có code và test cho toàn bộ module ở mục 5, đã phát hành bản thử `v0.1.0-rc.2`.
> Cập nhật: 2026-12-26. Đọc [PRODUCT.md](PRODUCT.md) trước để biết mục tiêu và phạm vi.

## 1. Ý tưởng chính

HTTP, gRPC, event, message, cron và job đều là **một method của controller trả về `gest.Route`**. Chúng chỉ khác nhau ở cách nhận dữ liệu vào và trả kết quả ra. Guard, interceptor, pipe và exception filter nằm ở lõi, nên chỉ viết một lần.

```text
HTTP      ─┐
gRPC      ─┤                 ┌──────────────── gest core ────────────────┐
Message   ─┤   transport     │ Guard → Interceptor → Pipe → Handler       │
Event     ─┼─► đổi sang ────►│                         │                  │
Cron, Job ─┤   Execution     │ Exception filter ◄──────┘ (khi có lỗi)     │
MCP       ─┘   Context       └────────────────────┬──────────────────────┘
                                                  ▼
                              transport đổi kết quả hoặc lỗi sang định dạng của mình
```

**Đã kiểm chứng:** mỗi transport có test chạy qua server thật trong tiến trình. Ví dụ `example/shop` dùng một guard cho cả HTTP, WebSocket và MCP; `example/grpc-greeter` dùng một guard cho gRPC và HTTP.

## 2. Cách viết từng loại handler

| NestJS | Gest | Có trả kết quả cho bên gọi |
|---|---|---|
| `@Get()`, `@Post()` | `gest.Get`, `gest.Post` | Có |
| `@GrpcMethod()` | `grpc.Unary` | Có |
| `@MessagePattern()` | `msg.Request` | Có |
| `@EventPattern()` | `msg.Event` | Không |
| `@OnEvent()` | `event.On` | Không |
| `@Cron()` | `schedule.Cron` | Không |
| `@Processor()` của BullMQ | `queue.Process` | Không |
| `@SubscribeMessage()` | `ws.On` | Tùy handler |
| `@Query()`, `@Mutation()`, `@ResolveField()` | `graphql.Query`, `graphql.Mutation`, `graphql.Field` | Có |
| `@CommandHandler()`, `@QueryHandler()` | `cqrs.OnCommand`, `cqrs.OnQuery` | Có |
| Không có sẵn trong lõi NestJS | `mcp.Tool` | Có |

### HTTP

```go
type UserController struct {
    gest.Controller `path:"/users"`
    users *UserService
}

func (c *UserController) Create() gest.Route {
    return gest.Post("", c.users.Create).Guards(RolesGuard("admin"))
}
```

Khi service đã có đúng dạng `func(ctx, In) (Out, error)`, có thể truyền thẳng như trên mà không cần viết hàm bọc.

### gRPC

```go
func (c *UserGrpcController) Create() gest.Route {
    return grpc.Unary(pb.UserService_Create_FullMethodName,
        func(ctx context.Context, in *pb.CreateUserRequest) (*pb.User, error) {
            // đổi kiểu protobuf sang DTO rồi gọi service
        }).Guards(RolesGuard("admin"))
}
```

- Tên method lấy từ hằng số do `protoc` sinh ra, không gõ chuỗi bằng tay.
- Cách này không dùng interface server do `protoc` sinh ra, nên trình biên dịch không báo khi thiếu method. Gest đối chiếu với mô tả protobuf lúc khởi động: thiếu method hoặc sai kiểu thì dừng ứng dụng.
- Streaming dùng `grpc.ServerStream`, `grpc.ClientStream` và `grpc.BidiStream`. Guard, interceptor và filter chạy một lần cho cả stream; pipe và validation không áp dụng cho từng message mà client gửi. Khi tắt ứng dụng, stream được chạy thêm `StreamGrace` (mặc định 5 giây) rồi bị ngắt.

### Microservice: message và event qua broker

```go
// Bên nhận
func (c *UserMessageController) Create() gest.Route {
    return msg.Request("users.create", c.users.Create)
}

func (c *MailController) OnUserCreated() gest.Route {
    return msg.Event("users.created", c.mail.SendWelcome).
        With(msg.Group("mail"), msg.Retry(5), msg.DeadLetter("users.created.dlq"))
}

// Bên gửi
user, err := msg.Send[User](ctx, client, "users.create", dto) // chờ kết quả
err = client.Emit(ctx, "users.created", UserCreated{ID: id})  // không chờ xử lý
```

### Event trong cùng một tiến trình

```go
func (c *AuditController) OnUserCreated() gest.Route {
    return event.On("user.created", c.audit.Record)
}
```

`event` và `msg.Event` **không thay thế nhau**. `event` nằm trong bộ nhớ và mất khi tiến trình dừng đột ngột. Việc không được phép mất, như gửi hóa đơn, phải dùng `msg.Event` hoặc `queue`.

### Cron và job

```go
func (c *ReportController) Daily() gest.Route {
    return schedule.Cron("0 2 * * *", c.reports.BuildDaily)
}

func (c *ImageController) Resize() gest.Route {
    return queue.Process("image.resize", c.images.Resize)
}
```

Số job chạy cùng lúc đặt ở `queue.Config`, áp dụng cho cả tiến trình.

## 3. Hợp đồng của lõi

| Thành phần | Trách nhiệm |
|---|---|
| `Route` | Loại transport, tên hoặc đường dẫn, handler có kiểu, guard, interceptor, tùy chọn riêng |
| `ExecutionContext` | `context.Context`, loại transport, tên route, đọc header hoặc metadata, người gọi đã xác thực |
| `Guard`, `Interceptor`, `Pipe`, `Filter` | Chỉ phụ thuộc `ExecutionContext`, không import Echo hay gRPC |
| `Transport` | `Mount(routes)`, `Start(ctx)`, `Stop(ctx)`; mỗi transport là một Go module riêng |

Lõi không import transport. Người chỉ dùng HTTP không phải tải gRPC, NATS hay Kafka.

### Lỗi

Handler trả về lỗi của gest, transport tự đổi sang định dạng của mình:

| Lỗi gest | HTTP | gRPC | Message | Event, job |
|---|---|---|---|---|
| `BadInput` | 400 | `InvalidArgument` | Trả lỗi cho bên gọi | Vào dead letter, không thử lại |
| `Unauthorized` | 401 | `Unauthenticated` | Trả lỗi | Vào dead letter |
| `Forbidden` | 403 | `PermissionDenied` | Trả lỗi | Vào dead letter |
| `NotFound` | 404 | `NotFound` | Trả lỗi | Vào dead letter |
| `Unavailable` | 503 | `Unavailable` | Trả lỗi | Thử lại |
| Lỗi khác, panic | 500 | `Internal` | Trả lỗi | Thử lại, hết lượt thì vào dead letter |

Lỗi không phải của gest chỉ trả về "internal error"; chi tiết nằm trong log.

### Xác thực

Header do bên gọi gửi không phải bằng chứng về quyền. Một guard xác thực kiểm tra token rồi ghi người gọi vào `ExecutionContext`; `RolesGuard` chỉ đọc từ đó. Với broker, bên gửi phải ký token hoặc hệ thống phải giới hạn quyền publish theo subject.

### Khởi động và tắt

1. **Khởi động:** kiểm tra module và route → kết nối database, broker → gắn route → mở cổng và nhận message. Lỗi ở bất kỳ bước nào đều dừng ứng dụng.
2. **Tắt:** `health` báo không sẵn sàng → ngừng nhận việc mới → chờ việc đang chạy, có giới hạn thời gian → đóng kết nối.

### Quy tắc cho event qua broker

- Giao **ít nhất một lần**: chỉ ack sau khi handler thành công. Handler phải chịu được message lặp.
- Mỗi message có ID, tên, thời điểm và trace ID để chống lặp và theo dõi.
- Mỗi broker công bố khả năng của mình. Route cần tính năng broker không có thì ứng dụng dừng khi khởi động.

| Broker | `msg.Request` | `msg.Event` bền | Ghi chú |
|---|---|---|---|
| NATS | Có sẵn | Có, với JetStream | Một broker phục vụ được cả hai kiểu. Subject của request không được nằm trong stream của event |
| RabbitMQ | Có, qua reply queue | Có | Tự kết nối lại |
| Kafka | Không hỗ trợ trong gest | Có | Hợp với event lưu lượng lớn |
| Redis Pub/Sub | Không | Không, mất khi bên nhận ngắt kết nối | Chỉ dùng cho thông báo tạm thời; route phải khai báo `msg.Ephemeral()` |

## 4. Cách khai báo input của MCP tool

Mỗi field mô tả bằng tag `jsonschema:"mô tả"`. Field không có `omitempty` là bắt buộc. Tag sai định dạng làm ứng dụng dừng khi khởi động.

## 5. Module cũ và module thay thế

| Module cũ | Hiện tại |
|---|---|
| `core`, `lifecycle`, `validate` | `core/gest` (đã xóa bản cũ) |
| `echofx` | `extension/echo` (đã xóa bản cũ) |
| `grpc`, `mcp` | Viết lại tại chỗ, API mới. MCP dùng Streamable HTTP thay cho SSE |
| `natsfx`, `rabitmqfx`, `kafkafx`, `redisfx` | `extension/msg` và 4 driver (đã xóa bản cũ) |
| `schedulefx`, `asynqfx` | `extension/schedule`, `extension/queue` (đã xóa bản cũ) |
| `socketiofx`, `graphqlfx` | Đã xóa, chỉ có tên package. WebSocket nằm ở `extension/ws` |
| `i18nfx` | `technique/i18n` (đã xóa bản cũ) |
| `cache`, `storage`, `gorm`, `mongo`, `query-builder` | Viết lại tại chỗ, API mới |
| `core/repository` | Module riêng, API mới |
| `health` | Thêm `health.Module`; `HealthReport` thành `Report`, `HealthStatus` thành `Status` |
| `config`, `log`, `version` | Giữ. Sửa lỗi loader của `config`, `WithZapOptions` và module Fx của `log` |
| Chưa có | `extension/event`, `extension/openapi`, `extension/graphql`, `extension/cqrs`, `gesttest`, CLI `cmd/gest` |

## 6. OpenAPI, CLI, GraphQL và CQRS

- `openapi.Module` tạo tài liệu OpenAPI 3.1 từ kiểu dữ liệu và tag `validate` của route HTTP, nên tài liệu không lệch với code. `openapi.Secure` chỉ ghi vào tài liệu; việc kiểm tra quyền vẫn do guard. Trang `/docs` tải Swagger UI từ unpkg.com; đặt `NoUI` nếu không muốn.
- `gest new` tạo project, `gest generate` tạo resource, module, controller, service, guard, interceptor, pipe, filter và tự thêm module mới vào `internal/app/module.go`. Lệnh không ghi đè file có sẵn. Test của CLI build và chạy test của chính project được tạo ra.

- `graphql.Module` tạo schema từ kiểu Go. Con trỏ là trường có thể `null`; tham số chỉ bắt buộc khi `validate` có `required`. Độ sâu, số trường và độ dài truy vấn đều có giới hạn. `graphql.Field` chạy một lần cho mỗi object trong danh sách.
- `cqrs`: mỗi command hoặc query là một struct có đúng một handler, chạy ngay trong goroutine của bên gọi và giữ nguyên người dùng đã xác thực. Saga là một `event.On` gọi `cqrs.Execute`.

## 7. Phần còn thiếu

- GraphQL subscription và gộp truy vấn (DataLoader) cho `graphql.Field`.
- Kafka mới test với một broker thật (4.1), chưa thử cụm nhiều broker, SASL và TLS. S3 mới test với MinIO và RustFS, chưa thử AWS S3.

**Bộ test chung:** `gesttest.TestTransport` kiểm tra guard chặn, dữ liệu sai, handler lỗi, panic và tắt êm. `msgtest.Suite` kiểm tra driver của broker. Transport hoặc driver mới phải chạy qua các bộ này.

## 8. Broker được hỗ trợ

NATS là broker chính thức (chốt ngày 2026-12-26): API được giữ ổn định và lỗi được ưu tiên sửa. RabbitMQ, Kafka và Redis Pub/Sub là thử nghiệm, API có thể đổi.
