package gest_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/fx"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/gesttest"
)

var quiet = gest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))

type DB struct{ dsn string }
type Store interface{ Name(id string) string }
type sqlStore struct{ db *DB }

func (s *sqlStore) Name(id string) string { return s.db.dsn + ":" + id }

type FindDTO struct {
	ID   string `json:"id" validate:"required"`
	Tags []struct {
		Label string `json:"label" validate:"required"`
	} `json:"tags" validate:"dive"`
}
type UserController struct {
	gest.Controller `path:"/users/"`
	store           Store
	trace           *[]string
}

func step(trace *[]string, s string) { *trace = append(*trace, s) }

func (c *UserController) Guards() []gest.Guard {
	return []gest.Guard{guard(c.trace, "controller guard")}
}
func (c *UserController) Filters() []gest.Filter {
	return []gest.Filter{gest.FilterFunc(func(_ *gest.ExecutionContext, err error) (any, error) {
		step(c.trace, "controller filter")
		return nil, err
	})}
}
func (c *UserController) FindOne() gest.Route {
	return gest.Get("/{id}", func(_ context.Context, in FindDTO) (string, error) {
		step(c.trace, "handler")
		if in.ID == "0" {
			return "", gest.NotFound("user %s", in.ID)
		}
		return c.store.Name(in.ID), nil
	}).Guards(guard(c.trace, "route guard")).
		Pipes(gest.PipeFunc(func(_ *gest.ExecutionContext, in any) error {
			step(c.trace, "pipe")
			in.(*FindDTO).ID = strings.TrimSpace(in.(*FindDTO).ID)
			return nil
		})).
		Interceptors(around(c.trace, "route")).
		Filters(gest.FilterFunc(func(_ *gest.ExecutionContext, err error) (any, error) {
			step(c.trace, "route filter")
			return nil, err
		}))
}
func guard(trace *[]string, s string) gest.Guard {
	return gest.GuardFunc(func(*gest.ExecutionContext) (bool, error) { step(trace, s); return true, nil })
}
func around(trace *[]string, s string) gest.Interceptor {
	return gest.InterceptorFunc(func(_ *gest.ExecutionContext, next gest.Next) (any, error) {
		step(trace, s+" before")
		defer step(trace, s+" after")
		return next()
	})
}

func userModule(trace *[]string) *gest.Module {
	db := gest.NewModule("database", gest.Providers(gest.Value(&DB{"pg"})), gest.Exports[*DB]())
	return gest.NewModule("user", gest.Imports(db),
		gest.Providers(gest.As[Store](func(db *DB) *sqlStore { return &sqlStore{db} })),
		gest.Controllers(func(s Store) *UserController { return &UserController{store: s, trace: trace} }))
}

func TestPipelineOrder(t *testing.T) {
	var trace []string
	app := gesttest.New(t, userModule(&trace), quiet, gest.WithGlobal(guard(&trace, "global guard"), around(&trace, "global")))
	if r := app.Routes()[0]; r.Pattern() != "/users/{id}" || r.Name() != "UserController.FindOne" {
		t.Errorf("route = %s %s", r.Name(), r.Pattern())
	}
	got, err := gesttest.Call[string](app, "UserController.FindOne", FindDTO{ID: " 7 "})
	if err != nil || got != "pg:7" {
		t.Fatalf("got %q, %v", got, err)
	}
	want := []string{"global guard", "controller guard", "route guard", "global before", "route before", "pipe", "handler", "route after", "global after"}
	if !reflect.DeepEqual(trace, want) {
		t.Errorf("trace = %q", trace)
	}

	trace = nil
	_, err = gesttest.Call[string](app, "UserController.FindOne", FindDTO{ID: "0"})
	if gest.AsError(err).Code != gest.CodeNotFound {
		t.Errorf("err = %v", err)
	}
	if n := len(trace); trace[n-2] != "route filter" || trace[n-1] != "controller filter" {
		t.Errorf("trace = %q", trace)
	}
}

func TestValidationDetails(t *testing.T) {
	var trace []string
	app := gesttest.New(t, userModule(&trace), quiet)
	_, err := gesttest.Call[string](app, "UserController.FindOne", map[string]any{"id": "", "tags": []any{map[string]any{}}})
	e := gest.AsError(err)
	fields, _ := e.Details.([]gest.FieldError)
	if e.Code != gest.CodeBadInput || len(fields) != 2 || fields[0].Field != "id" || fields[1].Field != "tags[0].label" {
		t.Errorf("err = %v, details = %+v", err, e.Details)
	}
	_, err = gesttest.Call[string](app, "UserController.FindOne", map[string]any{"id": 5})
	if gest.AsError(err).Code != gest.CodeBadInput {
		t.Errorf("malformed input: %v", err)
	}
}

func TestOverride(t *testing.T) {
	var trace []string
	app := gesttest.New(t, userModule(&trace), quiet, gest.WithOverride(gest.Value(&DB{"mock"})))
	if got, _ := gesttest.Call[string](app, "UserController.FindOne", FindDTO{ID: "1"}); got != "mock:1" {
		t.Errorf("got %q", got)
	}
}

type oneRoute struct {
	gest.Controller
	r gest.Route
}

func (c *oneRoute) Handle() gest.Route { return c.r }
func single(r gest.Route) gest.ModuleOption {
	return gest.Controllers(func() *oneRoute { return &oneRoute{r: r} })
}

func TestErrorsAndPanics(t *testing.T) {
	leak := errors.New("password")
	var next func() (string, error)
	r := gest.Get("", func(context.Context, gest.Empty) (string, error) { return next() })
	app := gesttest.New(t, gest.NewModule("m", single(r)), quiet)
	for _, tc := range []struct {
		fn   func() (string, error)
		code gest.Code
	}{
		{func() (string, error) { return "", leak }, gest.CodeInternal},
		{func() (string, error) { panic(leak) }, gest.CodeInternal},
		{func() (string, error) { return "", context.DeadlineExceeded }, gest.CodeTimeout},
		{func() (string, error) { return "", errors.Join(gest.Conflict("x"), leak) }, gest.CodeConflict},
	} {
		next = tc.fn
		_, err := gesttest.Call[string](app, "oneRoute.Handle", nil)
		if e := gest.AsError(err); e.Code != tc.code || strings.Contains(e.Message, "password") {
			t.Errorf("got %+v, want %s", e, tc.code)
		}
	}
}

func TestFilterRecoversAndPrincipal(t *testing.T) {
	r := gest.Get("", func(ctx context.Context, _ gest.Empty) (string, error) {
		if who, ok := gest.PrincipalFrom[string](ctx); ok {
			return who, nil
		}
		return "", gest.NotFound("nobody")
	}).Filters(gest.FilterFunc(func(_ *gest.ExecutionContext, err error) (any, error) { return "fallback", nil }))
	app := gesttest.New(t, gest.NewModule("m", single(r)), quiet)
	if got, err := gesttest.Call[string](app, "oneRoute.Handle", nil); got != "fallback" || err != nil {
		t.Errorf("got %q %v", got, err)
	}
	if got, _ := gesttest.Call[string](app, "oneRoute.Handle", nil, gesttest.Principal("an")); got != "an" {
		t.Errorf("got %q", got)
	}
}

func TestTimeoutInterceptor(t *testing.T) {
	r := gest.Get("", func(ctx context.Context, _ gest.Empty) (string, error) { <-ctx.Done(); return "", ctx.Err() }).
		Interceptors(gest.TimeoutInterceptor(time.Millisecond))
	app := gesttest.New(t, gest.NewModule("m", single(r)), quiet)
	if _, err := gesttest.Call[string](app, "oneRoute.Handle", nil); gest.AsError(err).Code != gest.CodeTimeout {
		t.Errorf("err = %v", err)
	}
}

func TestPointerInputIsValidated(t *testing.T) {
	r := gest.Post("", func(_ context.Context, in *FindDTO) (string, error) { return in.ID, nil })
	app := gesttest.New(t, gest.NewModule("m", single(r)), quiet)
	if got, err := gesttest.Call[string](app, "oneRoute.Handle", map[string]any{"id": "x"}); got != "x" || err != nil {
		t.Errorf("got %q %v", got, err)
	}
	if _, err := gesttest.Call[string](app, "oneRoute.Handle", nil); gest.AsError(err).Code != gest.CodeBadInput {
		t.Errorf("err = %v", err)
	}
}

func TestConfigurationErrors(t *testing.T) {
	ok := gest.Get("/x", func(context.Context, gest.Empty) (string, error) { return "", nil })
	private := gest.NewModule("database", gest.Providers(gest.Value(&DB{})))
	exported := gest.NewModule("exported", gest.Providers(gest.Value(&DB{})), gest.Exports[*DB]())
	needsDB := gest.Controllers(func(*DB) *oneRoute { return &oneRoute{r: ok} })
	type params struct {
		fx.In
		DB *DB
	}
	for name, tc := range map[string]struct {
		module *gest.Module
		want   string
	}{
		"not exported":      {gest.NewModule("user", gest.Imports(private), needsDB), `which module "database" does not make available here`},
		"fx.In field":       {gest.NewModule("user", gest.Imports(private), gest.Controllers(func(params) *oneRoute { return nil })), "does not make available"},
		"not imported":      {gest.NewModule("root", gest.Imports(exported, gest.NewModule("user", needsDB))), "does not make available"},
		"missing provider":  {gest.NewModule("user", needsDB), "missing type: *gest_test.DB"},
		"bad export":        {gest.NewModule("user", gest.Exports[*DB]()), "neither provides nor imports"},
		"duplicate":         {gest.NewModule("a", gest.Imports(exported), gest.Providers(gest.Value(&DB{}))), `module "exported" already provides`},
		"nil import":        {gest.NewModule("a", gest.Imports(nil)), "imports a nil module"},
		"value as provider": {gest.NewModule("a", gest.Providers(&DB{})), "wrap plain values with gest.Value"},
		"not a controller":  {gest.NewModule("a", gest.Controllers(func() *DB { return &DB{} })), "embed gest.Controller"},
		"empty route":       {gest.NewModule("a", single(gest.Route{})), "returned an empty route"},
		"same route twice":  {gest.NewModule("a", single(ok), single(ok)), "both handle http GET /x"},
		"broken enhancer":   {gest.NewModule("a", gest.Enhancers(func() (gest.Guard, error) { return nil, errors.New("no key") }), single(ok)), "no key"},
	} {
		t.Run(name, func(t *testing.T) {
			err := gest.New(tc.module, quiet, gest.WithTransport(&fake{kinds: []gest.Kind{gest.KindHTTP}})).Err()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
	if err := gest.New(gest.NewModule("a", single(ok)), quiet).Err(); err == nil || !strings.Contains(err.Error(), "no transport serves") {
		t.Errorf("err = %v", err)
	}
}

func TestGlobalModuleAndReExport(t *testing.T) {
	needsDB := gest.Controllers(func(*DB) *oneRoute {
		return &oneRoute{r: gest.Get("", func(context.Context, gest.Empty) (string, error) { return "", nil })}
	})
	shared := gest.NewModule("shared", gest.Global(), gest.Providers(gest.Value(&DB{})), gest.Exports[*DB]())
	gesttest.New(t, gest.NewModule("root", gest.Imports(shared, gest.NewModule("user", needsDB))), quiet)

	db := gest.NewModule("db", gest.Providers(gest.Value(&DB{})), gest.Exports[*DB]())
	infra := gest.NewModule("infra", gest.Imports(db), gest.Exports[*DB]())
	gesttest.New(t, gest.NewModule("user", gest.Imports(infra), needsDB), quiet)
}

type fake struct {
	kinds []gest.Kind
	name  string
	log   *[]string
	err   error
	rt    *gest.Runtime
}

func (f *fake) Kinds() []gest.Kind { return f.kinds }
func (f *fake) Mount(rt *gest.Runtime, _ []*gest.Route) error {
	f.rt = rt
	return nil
}
func (f *fake) Start(context.Context) error { f.add("start"); return f.err }
func (f *fake) Stop(context.Context) error  { f.add("stop"); return nil }
func (f *fake) add(s string) {
	if f.log != nil {
		*f.log = append(*f.log, s+" "+f.name)
	}
}

type internalFake struct{ fake }

func (*internalFake) Internal() {}

type notified struct {
	gest.Controller
	log *[]string
}

func (n *notified) Handle() gest.Route {
	return gest.Get("", func(context.Context, gest.Empty) (string, error) { return "", nil })
}
func (n *notified) BeforeShutdown(context.Context) { *n.log = append(*n.log, "notify") }

func lifecycleModule(log *[]string) *gest.Module {
	return gest.NewModule("m",
		gest.Providers(func(lc fx.Lifecycle) *DB {
			lc.Append(fx.Hook{
				OnStart: func(context.Context) error { *log = append(*log, "start db"); return nil },
				OnStop:  func(context.Context) error { *log = append(*log, "stop db"); return nil },
			})
			return &DB{}
		}),
		gest.Controllers(func(*DB) *notified { return &notified{log: log} }))
}

func TestLifecycleOrder(t *testing.T) {
	var log []string
	app := gest.New(lifecycleModule(&log), quiet, gest.WithTransport(
		&fake{kinds: []gest.Kind{gest.KindHTTP}, name: "http", log: &log},
		&internalFake{fake{kinds: []gest.Kind{gest.KindLocal}, name: "bus", log: &log}}))
	if err := app.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(app.Stop(context.Background()), app.Stop(context.Background())); err != nil {
		t.Fatal(err)
	}
	want := []string{"start db", "start bus", "start http", "notify", "stop http", "stop bus", "stop db"}
	if !reflect.DeepEqual(log, want) {
		t.Errorf("log = %q", log)
	}
}

func TestFailedStartStopsStartedTransports(t *testing.T) {
	var log []string
	app := gest.New(lifecycleModule(&log), quiet, gest.WithTransport(
		&fake{kinds: []gest.Kind{gest.KindHTTP}, name: "http", log: &log},
		&fake{kinds: []gest.Kind{gest.KindWS}, name: "ws", log: &log, err: errors.New("port taken")}))
	err := app.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "port taken") {
		t.Fatalf("err = %v", err)
	}
	want := []string{"start db", "start http", "start ws", "stop http", "stop db"}
	if !reflect.DeepEqual(log, want) {
		t.Errorf("log = %q", log)
	}
}

func TestRunReturnsTransportFailure(t *testing.T) {
	var log []string
	f := &fake{kinds: []gest.Kind{gest.KindHTTP}}
	app := gest.New(lifecycleModule(&log), quiet, gest.WithTransport(f))
	f.rt.Fail(errors.New("listener died"))
	if err := app.Run(); err == nil || !strings.Contains(err.Error(), "listener died") {
		t.Errorf("err = %v", err)
	}
	if log[len(log)-1] != "stop db" {
		t.Errorf("log = %q", log)
	}
}

func TestDrainer(t *testing.T) {
	var d gest.Drainer
	if err := d.Begin(); err != nil {
		t.Fatal(err)
	}
	var drained atomic.Bool
	done := make(chan struct{})
	go func() { _ = d.Drain(context.Background()); drained.Store(true); close(done) }()
	for d.Begin() == nil {
		d.End()
		time.Sleep(time.Millisecond)
	}
	if err := d.Continue(); err != nil {
		t.Error("running work may produce more work:", err)
	}
	d.End()
	if drained.Load() {
		t.Error("drained too early")
	}
	d.End()
	<-done
	if d.Continue() == nil {
		t.Error("accepted work after draining")
	}

	var busy gest.Drainer
	_ = busy.Begin()
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if err := busy.Drain(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
}
