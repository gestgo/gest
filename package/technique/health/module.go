package health

import (
	"context"
	"reflect"
	"time"

	"go.uber.org/fx"

	"github.com/gestgo/gest/package/core/gest"
)

// Module serves GET /health/live and GET /health/ready. Readiness runs the
// indicators, and turns false as soon as shutdown begins. indicators is a
// constructor that returns []Indicator; imports must export what it needs.
func Module(indicators any, imports ...*gest.Module) *gest.Module {
	if t := reflect.TypeOf(indicators); t == nil || t.Kind() != reflect.Func || t.NumOut() == 0 || t.Out(0) != reflect.TypeFor[[]Indicator]() {
		panic("health: Module needs a constructor that returns []health.Indicator")
	}
	return gest.NewModule("health", gest.Global(), gest.Imports(imports...),
		gest.Providers(indicators, newService), gest.Controllers(newController), gest.Exports[*Service]())
}

type params struct {
	fx.In
	Indicators []Indicator
	Runtime    *gest.Runtime
}

func newService(p params) *Service {
	return NewService(NewExecutor(p.Indicators...), p.Runtime.Logger())
}

type controller struct {
	gest.Controller `path:"/health"`
	s               *Service
}

func newController(s *Service) *controller { return &controller{s: s} }

// Live reports that the process responds. It checks nothing else, so that a
// broken database does not get every instance restarted.
func (c *controller) Live() gest.Route {
	return gest.Get("/live", func(context.Context, gest.Empty) (Report, error) {
		return Report{Status: StatusOK, Details: map[string]any{}}, nil
	})
}

// Ready reports whether the instance should receive traffic.
func (c *controller) Ready() gest.Route {
	return gest.Get("/ready", func(ctx context.Context, _ gest.Empty) (Report, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		report, err := c.s.Check(ctx)
		if err != nil {
			return report, gest.Unavailable("not ready").Wrap(err).WithDetails(report)
		}
		return report, nil
	})
}

// BeforeShutdown implements gest.ShutdownNotifier.
func (c *controller) BeforeShutdown(context.Context) { c.s.MarkShuttingDown() }
