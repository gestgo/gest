package gest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-playground/validator/v10"
	"go.uber.org/fx"
)

// AppOption configures an App.
type AppOption func(*settings)

type settings struct {
	log            *slog.Logger
	validator      Validator
	startTimeout   time.Duration
	stopTimeout    time.Duration
	shutdownDelay  time.Duration
	globals        []any
	overrides      []any
	transports     []Transport
	skipTransports bool
	fx             []fx.Option
}

// WithLogger sets the logger. The default is slog.Default.
func WithLogger(l *slog.Logger) AppOption { return func(s *settings) { s.log = l } }

// WithValidator replaces the default validator. Nil disables validation.
func WithValidator(v Validator) AppOption { return func(s *settings) { s.validator = v } }

// WithStartTimeout bounds start-up. The default is 30 seconds.
func WithStartTimeout(d time.Duration) AppOption { return func(s *settings) { s.startTimeout = d } }

// WithStopTimeout bounds shutdown, including the shutdown delay. The default
// is 30 seconds.
func WithStopTimeout(d time.Duration) AppOption { return func(s *settings) { s.stopTimeout = d } }

// WithShutdownDelay keeps serving for d after readiness turns false, so load
// balancers can notice.
func WithShutdownDelay(d time.Duration) AppOption { return func(s *settings) { s.shutdownDelay = d } }

// WithGlobal applies guards, interceptors, pipes or filters to every route.
// Use the Enhancers module option for ones that need injected dependencies.
func WithGlobal(enhancers ...any) AppOption {
	return func(s *settings) { s.globals = append(s.globals, enhancers...) }
}

// WithOverride replaces providers by type. It is meant for tests.
func WithOverride(ctors ...any) AppOption {
	return func(s *settings) { s.overrides = append(s.overrides, ctors...) }
}

// WithTransport adds a transport that needs no injected dependencies.
func WithTransport(ts ...Transport) AppOption {
	return func(s *settings) { s.transports = append(s.transports, ts...) }
}

// WithoutModuleTransports ignores transports declared by modules, except
// internal ones such as the event bus. It is meant for tests that call routes
// directly.
func WithoutModuleTransports() AppOption { return func(s *settings) { s.skipTransports = true } }

// WithFx adds raw fx options, for integrating existing fx modules.
func WithFx(opts ...fx.Option) AppOption { return func(s *settings) { s.fx = append(s.fx, opts...) } }

// App is a running application.
type App struct {
	fx     *fx.App
	err    error
	set    *settings
	rt     *Runtime
	routes []*Route

	external, internal []Transport
	notifiers          []ShutdownNotifier

	done     chan struct{}
	doneOnce sync.Once
	failure  error
	stopOnce sync.Once
	stopErr  error
}

type components struct {
	fx.In
	List []component `group:"gest.components"`
}

// New builds an application from its root module. Configuration errors are
// reported by Err, Start and Run.
func New(root *Module, opts ...AppOption) *App {
	v := validator.New(validator.WithRequiredStructEnabled())
	s := &settings{log: slog.Default(), validator: NewValidator(v), startTimeout: 30 * time.Second, stopTimeout: 30 * time.Second}
	for _, o := range opts {
		o(s)
	}
	a := &App{set: s, done: make(chan struct{})}
	a.rt = &Runtime{log: s.log, validator: s.validator, fail: a.finish, quit: func() { a.finish(nil) }}

	g, err := compile(root, s.overrides, s.skipTransports)
	if err != nil {
		a.err = err
		return a
	}
	options := append([]fx.Option{
		fx.NopLogger,
		fx.StartTimeout(s.startTimeout),
		fx.StopTimeout(s.stopTimeout),
		fx.Supply(a.rt), // lets providers use the application logger
	}, g.options...)
	options = append(options, s.fx...)
	// This hook is appended after every constructor has run, so transports
	// start last and stop first: databases and clients outlive the handlers.
	options = append(options, fx.Invoke(func(lc fx.Lifecycle, c components) error {
		if err := a.assemble(c.List); err != nil {
			return err
		}
		lc.Append(fx.Hook{OnStart: a.startTransports, OnStop: a.stopTransports})
		return nil
	}))
	a.fx = fx.New(options...)
	a.err = a.fx.Err()
	return a
}

// Err returns the error that prevents the application from starting, if any.
func (a *App) Err() error { return a.err }

// Routes returns every route, for inspection and documentation tools.
func (a *App) Routes() []*Route { return slices.Clone(a.routes) }

// Runtime returns the runtime that executes routes.
func (a *App) Runtime() *Runtime { return a.rt }

// Done is closed when the application asks to stop by itself.
func (a *App) Done() <-chan struct{} { return a.done }

// Start starts the application. It returns once every transport is ready.
func (a *App) Start(ctx context.Context) error {
	if a.err != nil {
		return a.err
	}
	ctx, cancel := context.WithTimeout(ctx, a.set.startTimeout)
	defer cancel()
	return a.fx.Start(ctx)
}

// Stop stops the application gracefully. It is safe to call more than once.
func (a *App) Stop(ctx context.Context) error {
	if a.err != nil {
		return a.err
	}
	a.stopOnce.Do(func() {
		ctx, cancel := context.WithTimeout(ctx, a.set.stopTimeout)
		defer cancel()
		a.stopErr = a.fx.Stop(ctx)
	})
	return a.stopErr
}

// Run starts the application, waits for SIGINT, SIGTERM or a transport
// failure, and stops it.
func (a *App) Run() error {
	if err := a.Start(context.Background()); err != nil {
		return err
	}
	select {
	case <-a.fx.Done():
	case <-a.done:
	}
	return errors.Join(a.failure, a.Stop(context.Background()))
}

// MustRun is Run for main functions: it logs an error and exits with status 1.
func (a *App) MustRun() {
	if err := a.Run(); err != nil {
		a.set.log.Error("application failed", "error", err)
		os.Exit(1)
	}
}

func (a *App) finish(err error) {
	a.doneOnce.Do(func() {
		a.failure = err
		if err != nil {
			a.set.log.Error("transport failed, shutting down", "error", err)
		}
		close(a.done)
	})
}

func (a *App) assemble(list []component) error {
	sort.Slice(list, func(i, j int) bool { return list[i].index < list[j].index })
	var transports []Transport
	for _, g := range a.set.globals {
		if !a.enhance(g) {
			return fmt.Errorf("gest: %T is not a guard, interceptor, pipe or filter", g)
		}
	}
	for _, c := range list {
		if t, ok := c.value.(Transport); ok {
			transports = append(transports, t)
			continue
		}
		if isController(c.value) {
			routes, err := discover(c.value)
			if err != nil {
				return err
			}
			a.routes = append(a.routes, routes...)
			if n, ok := c.value.(ShutdownNotifier); ok {
				a.notifiers = append(a.notifiers, n)
			}
			continue
		}
		if !a.enhance(c.value) {
			return fmt.Errorf("gest: %T is not a controller (embed gest.Controller), guard, interceptor, pipe, filter or transport", c.value)
		}
	}
	a.rt.routes = a.routes
	transports = append(transports, a.set.transports...)

	serving := map[Kind]Transport{}
	for _, t := range transports {
		for _, k := range t.Kinds() {
			if _, internal := serving[k].(InternalTransport); internal && a.set.skipTransports {
				continue // the module's own event bus wins over the test transport
			}
			if other := serving[k]; other != nil {
				return fmt.Errorf("gest: both %T and %T serve %s routes", other, t, k)
			}
			serving[k] = t
		}
	}
	byKind := map[Kind][]*Route{}
	unique := map[string]*Route{}
	for _, r := range a.routes {
		if serving[r.kind] == nil {
			return fmt.Errorf("gest: %s is a %s route but no transport serves that kind; import the transport's module", r.name, r.kind)
		}
		switch r.kind {
		case KindEvent, KindLocal, KindCron: // several handlers are allowed
		default:
			key := strings.Join([]string{string(r.kind), r.method, r.pattern}, " ")
			if other := unique[key]; other != nil {
				return fmt.Errorf("gest: %s and %s both handle %s", other.name, r.name, key)
			}
			unique[key] = r
		}
		byKind[r.kind] = append(byKind[r.kind], r)
	}
	for _, t := range transports {
		var routes []*Route
		for _, k := range t.Kinds() {
			if serving[k] == t {
				routes = append(routes, byKind[k]...)
			}
		}
		if err := t.Mount(a.rt, routes); err != nil {
			return fmt.Errorf("gest: mount %T: %w", t, err)
		}
		if _, ok := t.(InternalTransport); ok {
			a.internal = append(a.internal, t)
		} else {
			a.external = append(a.external, t)
		}
	}
	return nil
}

func (a *App) enhance(v any) bool {
	ok := false
	if g, is := v.(Guard); is {
		a.rt.guards, ok = append(a.rt.guards, g), true
	}
	if i, is := v.(Interceptor); is {
		a.rt.interceptors, ok = append(a.rt.interceptors, i), true
	}
	if p, is := v.(Pipe); is {
		a.rt.pipes, ok = append(a.rt.pipes, p), true
	}
	if f, is := v.(Filter); is {
		a.rt.filters, ok = append(a.rt.filters, f), true
	}
	return ok
}

func (a *App) startTransports(ctx context.Context) error {
	var started []Transport
	for _, t := range concat(a.internal, a.external) {
		if err := t.Start(ctx); err != nil {
			// fx does not call OnStop for a hook whose OnStart failed.
			for i := len(started) - 1; i >= 0; i-- {
				err = errors.Join(err, started[i].Stop(ctx))
			}
			return fmt.Errorf("gest: start %T: %w", t, err)
		}
		started = append(started, t)
	}
	return nil
}

func (a *App) stopTransports(ctx context.Context) error {
	for _, n := range a.notifiers {
		n.BeforeShutdown(ctx)
	}
	if a.set.shutdownDelay > 0 {
		select {
		case <-time.After(a.set.shutdownDelay):
		case <-ctx.Done():
		}
	}
	var errs []error
	for _, group := range [][]Transport{a.external, a.internal} {
		results := make([]error, len(group))
		var wg sync.WaitGroup
		for i, t := range group {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := t.Stop(ctx); err != nil {
					results[i] = fmt.Errorf("gest: stop %T: %w", t, err)
				}
			}()
		}
		wg.Wait()
		errs = append(errs, results...)
	}
	return errors.Join(errs...)
}

var controllerType = reflect.TypeFor[Controller]()

func controllerField(v any) (reflect.StructField, bool) {
	t := reflect.TypeOf(v)
	if t == nil || t.Kind() != reflect.Pointer || t.Elem().Kind() != reflect.Struct {
		return reflect.StructField{}, false
	}
	for i := 0; i < t.Elem().NumField(); i++ {
		if f := t.Elem().Field(i); f.Anonymous && f.Type == controllerType {
			return f, true
		}
	}
	return reflect.StructField{}, false
}

func isController(v any) bool { _, ok := controllerField(v); return ok }

// discover calls every exported method with signature func() Route.
// Controller-wide enhancers come from the optional methods Guards,
// Interceptors, Pipes and Filters.
func discover(c any) (routes []*Route, err error) {
	field, _ := controllerField(c)
	v := reflect.ValueOf(c)
	name := v.Type().Elem().Name()
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("gest: declaring the routes of %s panicked: %v", name, p)
		}
	}()
	for i := 0; i < v.NumMethod(); i++ {
		declare, ok := v.Method(i).Interface().(func() Route)
		if !ok {
			continue
		}
		r := declare()
		r.name = name + "." + v.Type().Method(i).Name
		if r.call == nil {
			return nil, fmt.Errorf("gest: %s returned an empty route", r.name)
		}
		if r.kind == KindHTTP {
			r.pattern = joinPath(field.Tag.Get("path"), r.pattern)
		}
		if g, ok := c.(interface{ Guards() []Guard }); ok {
			r.guards = concat(g.Guards(), r.guards)
		}
		if g, ok := c.(interface{ Interceptors() []Interceptor }); ok {
			r.interceptors = concat(g.Interceptors(), r.interceptors)
		}
		if g, ok := c.(interface{ Pipes() []Pipe }); ok {
			r.pipes = concat(g.Pipes(), r.pipes)
		}
		if g, ok := c.(interface{ Filters() []Filter }); ok {
			r.filters = concat(r.filters, g.Filters())
		}
		routes = append(routes, &r)
	}
	if len(routes) == 0 {
		return nil, fmt.Errorf("gest: controller %s has no method that returns gest.Route", name)
	}
	return routes, nil
}

func joinPath(parts ...string) string {
	path := ""
	for _, p := range parts {
		if p = strings.Trim(p, "/"); p != "" {
			path += "/" + p
		}
	}
	if path == "" {
		return "/"
	}
	return path
}
