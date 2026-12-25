// Package orders takes orders.
package orders

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/extension/event"
	"github.com/gestgo/gest/package/extension/graphql"
	"github.com/gestgo/gest/package/extension/mcp"
	"github.com/gestgo/gest/package/extension/openapi"
	"github.com/gestgo/gest/package/extension/schedule"
	"github.com/gestgo/gest/package/extension/ws"
	"github.com/gestgo/gest/package/technique/health"
)

// Module is the orders module.
var Module = gest.NewModule("orders",
	gest.Providers(NewService),
	gest.Controllers(NewController, NewEventController),
	gest.Exports[*Service](),
)

// Order is an order.
type Order struct {
	ID     string `json:"id"`
	Item   string `json:"item"`
	Amount int    `json:"amount"`
	Buyer  string `json:"buyer"`
}

// CreateDTO is the input for an order. It is validated on every transport.
type CreateDTO struct {
	Item   string `json:"item" validate:"required" jsonschema:"What to buy"`
	Amount int    `json:"amount" validate:"min=1,max=100" jsonschema:"How many"`
}

// FindDTO selects an order.
type FindDTO struct {
	ID string `param:"id" validate:"required"`
}

// User is an authenticated caller.
type User struct{ Name string }

// A real application would verify a signed token.
var tokens = map[string]User{"an-token": {"an"}, "binh-token": {"binh"}}

func authenticate(header string) (User, error) {
	u, ok := tokens[strings.TrimPrefix(header, "Bearer ")]
	if !ok {
		return User{}, gest.Unauthorized("invalid token")
	}
	return u, nil
}

// AuthenticateRequest authenticates a WebSocket connection.
func AuthenticateRequest(r *http.Request) (any, error) {
	return authenticate(r.Header.Get("Authorization"))
}

// AuthGuard lets authenticated callers through. It does not know which
// transport the call came from.
var AuthGuard = gest.GuardFunc(func(ec *gest.ExecutionContext) (bool, error) {
	if ec.Principal() != nil { // set when the connection was made
		return true, nil
	}
	u, err := authenticate(ec.Header("Authorization"))
	if err != nil {
		return false, err
	}
	ec.SetPrincipal(u)
	return true, nil
})

// Service keeps orders in memory.
type Service struct {
	bus    *event.Bus
	mu     sync.Mutex
	orders []Order
}

// NewService creates the service.
func NewService(bus *event.Bus) *Service { return &Service{bus: bus} }

// Create stores an order and announces it.
func (s *Service) Create(ctx context.Context, in CreateDTO) (Order, error) {
	u, _ := gest.PrincipalFrom[User](ctx)
	s.mu.Lock()
	o := Order{ID: strconv.Itoa(len(s.orders) + 1), Item: in.Item, Amount: in.Amount, Buyer: u.Name}
	s.orders = append(s.orders, o)
	s.mu.Unlock()
	return o, s.bus.Emit(ctx, "order.created", o)
}

// FindOne returns an order of the caller.
func (s *Service) FindOne(ctx context.Context, in FindDTO) (Order, error) {
	u, _ := gest.PrincipalFrom[User](ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.orders {
		if o.ID == in.ID && o.Buyer == u.Name {
			return o, nil
		}
	}
	return Order{}, gest.NotFound("order %s not found", in.ID)
}

// List returns the orders of the caller.
func (s *Service) List(ctx context.Context, _ gest.Empty) ([]Order, error) {
	u, _ := gest.PrincipalFrom[User](ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.orders), func(o Order) bool { return o.Buyer != u.Name }), nil
}

// Check implements health.Indicator.
func (s *Service) Check(context.Context) health.IndicatorResult { return health.Up("orders", nil) }

// Controller exposes the same service over HTTP, GraphQL, WebSocket and MCP.
type Controller struct {
	gest.Controller `path:"/orders"`
	s               *Service
}

// NewController creates the controller.
func NewController(s *Service) *Controller { return &Controller{s: s} }

// Create handles POST /orders.
func (c *Controller) Create() gest.Route {
	return gest.Post("", c.s.Create).Guards(AuthGuard).With(openapi.Secure("token"))
}

// FindOne handles GET /orders/{id}.
func (c *Controller) FindOne() gest.Route {
	return gest.Get("/{id}", c.s.FindOne).Guards(AuthGuard).With(openapi.Secure("token"))
}

// Orders is the GraphQL query orders.
func (c *Controller) Orders() gest.Route { return graphql.Query("orders", c.s.List).Guards(AuthGuard) }

// CreateOrder is the GraphQL mutation createOrder.
func (c *Controller) CreateOrder() gest.Route {
	return graphql.Mutation("createOrder", c.s.Create).Guards(AuthGuard)
}

// CreateBySocket handles the WebSocket event orders.create.
func (c *Controller) CreateBySocket() gest.Route {
	return ws.On("orders.create", c.s.Create).Guards(AuthGuard)
}

// CreateByAgent lets AI agents place orders.
func (c *Controller) CreateByAgent() gest.Route {
	return mcp.Tool("create_order", "Places an order", c.s.Create).Guards(AuthGuard)
}

// EventController reacts to events and time.
type EventController struct {
	gest.Controller
	sockets *ws.Server
}

// NewEventController creates the controller.
func NewEventController(sockets *ws.Server) *EventController {
	return &EventController{sockets: sockets}
}

// OnCreated tells every connected client that something was sold.
func (c *EventController) OnCreated() gest.Route {
	return event.On("order.created", func(_ context.Context, o Order) error {
		return c.sockets.Broadcast("sold", map[string]string{"item": o.Item})
	})
}

// Heartbeat runs every minute.
func (c *EventController) Heartbeat() gest.Route {
	return schedule.Every(time.Minute, func(context.Context) error {
		return c.sockets.Broadcast("ping", nil)
	})
}
