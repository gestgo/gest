# Gest: Vision, Product Goal và Strategy

> Trạng thái: bản nháp, chờ maintainer duyệt.
> Cập nhật: 2026-12-26, dựa trên code trong nhánh `docs/product-strategy`.
> Thiết kế kỹ thuật của từng transport và module: [DESIGN.md](DESIGN.md).
> Mục có nhãn **[Giả định]** chưa được kiểm chứng với người dùng thật.

## Tóm tắt

- **Vision:** gest là NestJS của Go: một framework backend có kiến trúc rõ ràng, để mọi service trong team được tổ chức giống nhau.
- **Product Goal (v0.1, đến 2027-03-31):** lập trình viên biết NestJS dựng được một API CRUD có module, DI, validation, phân quyền và test trong 30 phút, rồi dùng lại chính guard đó cho gRPC.
- **Strategy:** làm trọn phần lõi của NestJS trước, theo cách tự nhiên với Go và dựa trên Uber Fx. Sau đó mới mở rộng transport và tích hợp.

## 1. Product Vision

> Dành cho các team xây backend bằng Go cần một cấu trúc chung khi dự án lớn dần, gest là framework đưa kiến trúc của NestJS vào Go: module, dependency injection, và một chuỗi xử lý request thống nhất. Khác với Gin hay Echo, gest quy định cách tổ chức cả ứng dụng, không chỉ định tuyến. Cùng một guard, pipe hay interceptor dùng được cho HTTP, gRPC, message queue và MCP.

### Người dùng

| Nhóm | Nhu cầu | Ưu tiên |
|---|---|---|
| Lập trình viên NestJS chuyển sang Go | Giữ cách tổ chức code quen thuộc, không phải tự ghép từng thư viện | Chính |
| Team Go có nhiều service, mỗi service một cấu trúc | Quy ước chung, người mới vào đọc được ngay | Chính, sau v0.1 |
| Người cần router tối giản hoặc hiệu năng tối đa | Ít lớp trung gian | Không phục vụ |

**[Giả định]** Lập trình viên NestJS sang Go muốn giữ kiến trúc cũ, thay vì học theo phong cách Go tối giản. Đây là giả định quan trọng nhất của sản phẩm.

### Nguyên tắc sản phẩm

1. **Giống NestJS về khái niệm, giống Go về cách viết.** Giữ tên gọi và thứ tự xử lý của NestJS. Controller là struct, mỗi method là một route; thay decorator bằng giá trị `gest.Route` mà method trả về.
2. **Viết một lần, dùng cho mọi transport.** Guard, interceptor và filter không phụ thuộc vào Echo hay gRPC.
3. **Có mặc định tốt, vẫn mở được bên dưới.** Người dùng luôn lấy được `*echo.Echo`, `*grpc.Server` khi cần.
4. **Sai thì báo ngay khi khởi động.** Thiếu provider, trùng cổng hay import sai module đều phải dừng ứng dụng với thông báo dễ hiểu.

## 2. Hiện trạng so với NestJS

| Khái niệm NestJS | Gest | Còn thiếu |
|---|---|---|
| Module, provider, DI | `gest.NewModule`, có kiểm tra `imports`/`exports` khi khởi động | |
| Controller, pipe, validation, guard, interceptor, exception filter | Có, dùng chung cho mọi transport | |
| Microservice | gRPC (có streaming), NATS, RabbitMQ, Kafka, Redis Pub/Sub | |
| Event, cron, job, WebSocket | Có | |
| Testing | `gesttest`: thay provider, gọi route không cần mở cổng | |
| Cache, database, storage, i18n, health | Có | |
| CLI | `gest new`, `gest generate` | |
| GraphQL, CQRS | `extension/graphql`, `extension/cqrs` | Subscription, DataLoader |
| OpenAPI | `openapi.Module`, có Swagger UI | |

Còn thiếu để phát hành: trang tài liệu, và bản phát hành đầu tiên của các module.

## 3. Product Goal

### Mục tiêu hiện tại: gest v0.1, đến 2027-03-31

> Một lập trình viên biết NestJS dựng được API CRUD có module, DI, validation, phân quyền và test trong 30 phút, rồi dùng lại chính guard đó cho gRPC.

| Chỉ số | Hiện tại | Mục tiêu |
|---|---|---|
| Thời gian làm xong bài CRUD theo tài liệu, đo trên 5 lập trình viên NestJS | Chưa đo được | Ít nhất 4 trên 5 người ≤ 30 phút |
| Khái niệm lõi có code, test và trang tài liệu: module, provider, controller, pipe, guard, interceptor, exception filter, testing | 8 trên 8 có code và test, chưa có trang tài liệu | 8 trên 8 |
| Guard, interceptor và filter chạy trên cả HTTP và gRPC mà không sửa code | Có test, CI chưa chạy lần nào | Có, được kiểm tra trong CI |
| Service thật dùng gest, không tính example | Chưa ghi nhận | 2, gồm ít nhất 1 ngoài nhóm maintainer |

**Cam kết hỗ trợ trong v0.1:** lõi, HTTP, gRPC, NATS, OpenAPI, CLI, event trong tiến trình và testing.

**Có code nhưng ghi "thử nghiệm":** RabbitMQ, Kafka, Redis Pub/Sub, cron, job queue, MCP, WebSocket, GraphQL, CQRS và các module tích hợp. Phát hành cùng lúc, chưa cam kết giữ API.

### Các mục tiêu tiếp theo

| Phiên bản | Mục tiêu | Điều kiện bắt đầu |
|---|---|---|
| v0.2 | Microservice ổn định: cron, job queue, health chuyển từ "thử nghiệm" sang hỗ trợ chính thức | v0.1 đạt mục tiêu |
| v0.3 | MCP, WebSocket, database và cache được hỗ trợ chính thức; GraphQL subscription nếu có nhu cầu | Chọn theo yêu cầu của người dùng thật |
| v1.0 | Cam kết giữ tương thích API | Ít nhất 5 service thật, API ổn định 3 tháng |

## 4. Product Strategy

### Bối cảnh cạnh tranh

| Nhóm | Dự án (star, 12/2026) | Ý nghĩa với gest |
|---|---|---|
| Nguồn cảm hứng | [NestJS](https://github.com/nestjs/nest) (~77.400) | Kiến trúc này được đón nhận rộng rãi ở TypeScript; chưa chứng minh được ở Go |
| "NestJS cho Go" | [GoNest](https://github.com/0xfurai/gonest) (7), [modkit](https://github.com/go-modkit/modkit) (2) | Chưa ai dẫn đầu, nhưng cũng là tín hiệu nhu cầu có thể thấp |
| Framework microservice Go | [go-zero](https://github.com/zeromicro/go-zero) (~33.500), [Kratos](https://github.com/go-kratos/kratos) (~26.100), [GoFr](https://github.com/gofr-dev/gofr) (~20.700) | Mạnh về hạ tầng và tính năng; gest không đua số lượng tích hợp |

GoNest đã giới thiệu đủ module, guard, interceptor, pipe và filter; modkit có module, CLI và tài liệu. **Có đủ khái niệm NestJS vì vậy mới là điều kiện cần, chưa phải điểm khác biệt.**

### Gest thắng bằng gì

1. **Một chuỗi xử lý cho mọi transport.** Guard viết cho HTTP chạy được với gRPC, rồi MCP và message queue. Đây là lời hứa khó nhất và cũng là điểm khác biệt chính.
2. **Handler có kiểu rõ ràng.** Handler nhận thẳng DTO đã validate, không ép kiểu từ context.
3. **Dựa trên Uber Fx.** Không tự viết DI, và dùng lại được các module Fx có sẵn.
4. **Đường chuyển từ NestJS rõ ràng.** Tài liệu đặt code NestJS và gest cạnh nhau cho từng khái niệm.

### Hình dạng API mong muốn

Controller viết theo kiểu class của NestJS: một struct, mỗi method là một route, thông tin route và guard nằm ngay tại method. Gest tự tìm các method trả về `gest.Route`, nên không cần hàm đăng ký route riêng.

API hiện có trong `core/gest`:

```go
var UserModule = gest.NewModule("user",
    gest.Imports(DatabaseModule),
    gest.Controllers(NewUserController),
    gest.Providers(NewUserService),
    gest.Exports[*UserService](),
)

// Controller là một struct, tương đương class có @Controller("/users").
type UserController struct {
    gest.Controller `path:"/users"`
    users *UserService
}

func NewUserController(users *UserService) *UserController {
    return &UserController{users: users}
}

// Mỗi method là một route, tương đương @Post() và @UseGuards(...).
// DTO đã được bind và validate trước khi vào handler.
func (c *UserController) Create() gest.Route {
    return gest.Post("", func(ctx context.Context, in CreateUserDTO) (*User, error) {
        return c.users.Create(ctx, in)
    }).Guards(RolesGuard("admin"))
}

func (c *UserController) FindOne() gest.Route {
    return gest.Get("/{id}", func(ctx context.Context, in FindUserDTO) (*User, error) {
        return c.users.FindOne(ctx, in.ID)
    })
}
```

Thứ tự xử lý giữ như NestJS:

```text
Middleware → Guard → Interceptor (trước) → Pipe → Handler → Interceptor (sau)
Lỗi ở bất kỳ bước nào từ Guard trở đi → Exception filter
```

### Lựa chọn chiến lược

| Chọn | Không chọn | Lý do |
|---|---|---|
| Hoàn thiện lõi | Thêm extension | Người dùng chọn gest vì kiến trúc; thêm tích hợp không bù được lõi khó dùng |
| Controller là struct, mỗi method trả về `gest.Route` | Khai báo route và guard bằng comment kèm sinh code | Trình biên dịch bắt lỗi, IDE hỗ trợ tốt |
| Fx làm lõi DI, ẩn sau API của gest | Tự viết DI container | Fx đã được dùng rộng rãi; công sức dành cho phần khác biệt |
| Echo là HTTP adapter duy nhất trong v0.1 | Hỗ trợ cả Gin, Fiber | Giữ phạm vi nhỏ; `gest.Route` không phụ thuộc Echo để thêm adapter sau |
| Cho phép phá vỡ API trước v1.0 | Giữ tương thích với code 2023 | Chưa ghi nhận người dùng ngoài; đây là lúc sửa rẻ nhất |

### Lộ trình v0.1

| Giai đoạn | Kết quả | Trạng thái |
|---|---|---|
| **1. Lõi và transport** | Module, controller, chuỗi xử lý, các transport, testing | Xong phần code |
| **2. Nền** | `LICENSE`, CI chạy xanh, phát hành bản thử của từng module | Có `LICENSE` và file CI; chưa chạy CI, chưa phát hành |
| **3. Trải nghiệm** | CLI, OpenAPI, tài liệu đối chiếu NestJS | Có CLI, OpenAPI và bảng đối chiếu trong README; chưa có trang tài liệu |
| **4. Dùng thật** | 5 lập trình viên NestJS làm thử bài CRUD, 2 service thật, phát hành v0.1 | Hoãn đến khi đủ chức năng |

### Rủi ro và điểm dừng

| Rủi ro | Dấu hiệu | Cách xử lý |
|---|---|---|
| Cộng đồng Go không thích framework nhiều quy ước | Trong đợt thử ở giai đoạn 4, dưới 3 trên 5 lập trình viên NestJS đang viết Go muốn dùng tiếp | Xem lại nhóm người dùng trước khi phát hành v0.1 |
| Chuỗi xử lý chung quá phức tạp vì HTTP và gRPC khác nhau | Guard phải viết nhánh riêng cho từng transport | Thu hẹp phần dùng chung còn guard và filter |
| Quá nhiều module so với người bảo trì | Lỗi ở module thử nghiệm không ai sửa trong 1 tháng | Bỏ module đó khỏi bản phát hành |

## 5. Quyết định đã chốt

- Gest là framework kiểu NestJS; controller là struct, mỗi method là một route.
- Được phá vỡ API cũ.
- Giấy phép MIT.
- NATS là broker chính thức; các broker khác là thử nghiệm.
- Làm đủ chức năng trước, chưa mời người ngoài làm thử.
- AI làm việc liên tục, nên tốc độ viết code không còn là giới hạn. Mốc v0.1 phụ thuộc vào người thật: 5 lập trình viên NestJS làm thử, 2 service chạy thật và thời gian maintainer duyệt.
