// Package schedule runs handlers at fixed times.
package schedule

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/gestgo/gest/package/core/gest"
)

type everyKey struct{}

// Cron runs fn on a five-field cron schedule, or a descriptor like "@hourly".
// Runs of one handler never overlap: a time that passes while the previous run
// is still busy is skipped.
func Cron(spec string, fn func(context.Context) error) gest.Route {
	return gest.NewRoute(gest.KindCron, "", spec, func(ctx context.Context, _ gest.Empty) (gest.Empty, error) {
		return gest.Empty{}, fn(ctx)
	})
}

// Every runs fn each time d has passed since the previous run was due.
func Every(d time.Duration, fn func(context.Context) error) gest.Route {
	return Cron("every "+d.String(), fn).With(gest.Meta(everyKey{}, d))
}

// Locker lets only one instance of a service run each tick. key identifies the
// handler and the due time; hold it for at least ttl.
type Locker interface {
	TryLock(ctx context.Context, key string, ttl time.Duration) (bool, error)
}

// Config configures the scheduler.
type Config struct {
	// Location interprets cron schedules. The default is time.Local.
	Location *time.Location
	// Locker is required when several instances run the same schedules and each
	// tick must run once. Nil runs every tick in every instance.
	Locker Locker
	// LockTTL is passed to Locker. It must exceed the clock difference between
	// instances. The default is one minute.
	LockTTL time.Duration
}

// Module runs the application's schedules.
func Module(cfg Config) *gest.Module { return ModuleFrom(gest.Value(cfg)) }

// ModuleFrom is Module with a Config built from injected dependencies.
func ModuleFrom(ctor any, imports ...*gest.Module) *gest.Module {
	return gest.NewModule("schedule", gest.Imports(imports...), gest.Providers(ctor), gest.Transports(New))
}

type job struct {
	route *gest.Route
	next  func(time.Time) time.Time
}

// Scheduler is the cron transport.
type Scheduler struct {
	cfg    Config
	rt     *gest.Runtime
	jobs   []job
	quit   chan struct{}
	once   sync.Once
	loops  gest.Drainer
	ctx    context.Context
	cancel context.CancelFunc
}

// New creates the transport. Most applications use Module instead.
func New(cfg Config) *Scheduler {
	if cfg.Location == nil {
		cfg.Location = time.Local
	}
	if cfg.LockTTL <= 0 {
		cfg.LockTTL = time.Minute
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Scheduler{cfg: cfg, quit: make(chan struct{}), ctx: ctx, cancel: cancel}
}

// Kinds implements gest.Transport.
func (s *Scheduler) Kinds() []gest.Kind { return []gest.Kind{gest.KindCron} }

// Mount implements gest.Transport.
func (s *Scheduler) Mount(rt *gest.Runtime, routes []*gest.Route) error {
	s.rt = rt
	for _, r := range routes {
		if d, ok := r.Value(everyKey{}).(time.Duration); ok {
			if d <= 0 {
				return fmt.Errorf("%s: interval %s is not positive", r.Name(), d)
			}
			// Aligned to the epoch, so all instances agree on the due time.
			s.jobs = append(s.jobs, job{r, func(t time.Time) time.Time {
				return time.Unix(0, (t.UnixNano()/int64(d)+1)*int64(d))
			}})
			continue
		}
		parsed, err := cron.ParseStandard(r.Pattern())
		if err != nil {
			return fmt.Errorf("%s: %w", r.Name(), err)
		}
		if parsed.Next(time.Now()).IsZero() {
			return fmt.Errorf("%s: schedule %q never fires", r.Name(), r.Pattern())
		}
		s.jobs = append(s.jobs, job{r, func(t time.Time) time.Time { return parsed.Next(t.In(s.cfg.Location)) }})
	}
	return nil
}

// Start implements gest.Transport.
func (s *Scheduler) Start(context.Context) error {
	for _, j := range s.jobs {
		if err := s.loops.Begin(); err != nil {
			return err
		}
		go s.loop(j)
	}
	return nil
}

func (s *Scheduler) loop(j job) {
	defer s.loops.End()
	due := j.next(time.Now())
	for {
		timer := time.NewTimer(time.Until(due))
		select {
		case <-s.quit:
			timer.Stop()
			return
		case <-timer.C:
		}
		s.fire(j.route, due)
		// Timers may fire a hair early; never schedule the same tick twice.
		from := time.Now()
		if from.Before(due) {
			from = due
		}
		due = j.next(from)
	}
}

func (s *Scheduler) fire(r *gest.Route, due time.Time) {
	if s.cfg.Locker != nil {
		key := fmt.Sprintf("gest:cron:%s:%d", r.Name(), due.UnixMilli())
		ok, err := s.cfg.Locker.TryLock(s.ctx, key, s.cfg.LockTTL)
		if err != nil {
			s.rt.Logger().Error("cron tick skipped, lock failed", "route", r.Name(), "error", err)
			return
		}
		if !ok {
			return
		}
	}
	if _, err := s.rt.Execute(s.ctx, r, gest.Input{Raw: due}); err != nil {
		if e := gest.AsError(err); e.Code != gest.CodeInternal { // internal errors are already logged
			s.rt.Logger().Error("cron handler failed", "route", r.Name(), "error", e)
		}
	}
}

// Stop implements gest.Transport.
func (s *Scheduler) Stop(ctx context.Context) error {
	defer s.cancel()
	s.once.Do(func() { close(s.quit) })
	return s.loops.Drain(ctx)
}
