package schedule_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/gesttest"
	"github.com/gestgo/gest/package/extension/schedule"
)

var quiet = gest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))

type jobs struct {
	gest.Controller
	r gest.Route
}

func (j *jobs) Run() gest.Route { return j.r }
func module(cfg schedule.Config, r gest.Route) *gest.Module {
	return gest.NewModule("m", gest.Imports(schedule.Module(cfg)), gest.Controllers(func() *jobs { return &jobs{r: r} }))
}

func TestEverySurvivesFailuresAndNeverOverlaps(t *testing.T) {
	var runs, active atomic.Int32
	gesttest.Start(t, module(schedule.Config{}, schedule.Every(10*time.Millisecond, func(context.Context) error {
		if active.Add(1) != 1 {
			t.Error("runs overlap")
		}
		defer active.Add(-1)
		time.Sleep(25 * time.Millisecond)
		switch runs.Add(1) {
		case 1:
			return errors.New("x")
		case 2:
			panic("x")
		}
		return nil
	})), quiet)
	gesttest.Eventually(t, "four runs", func() bool { return runs.Load() >= 4 })
}

func TestCronFires(t *testing.T) {
	ran := make(chan struct{}, 10)
	gesttest.Start(t, module(schedule.Config{Location: time.UTC}, schedule.Cron("@every 1s", func(context.Context) error { ran <- struct{}{}; return nil })), quiet)
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("did not fire")
	}
}

func TestStopWaitsForRunningJob(t *testing.T) {
	inside, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var finished atomic.Bool
	app := gest.New(module(schedule.Config{}, schedule.Every(time.Millisecond, func(context.Context) error {
		once.Do(func() { close(inside) })
		<-release
		finished.Store(true)
		return nil
	})), quiet)
	if err := app.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-inside
	done := make(chan error)
	go func() { done <- app.Stop(context.Background()) }()
	select {
	case <-done:
		t.Fatal("stopped too early")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil || !finished.Load() {
		t.Error(err, finished.Load())
	}
}

type memLock struct {
	mu   sync.Mutex
	keys map[string]bool
}

func (l *memLock) TryLock(_ context.Context, key string, _ time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.keys[key] {
		return false, nil
	}
	l.keys[key] = true
	return true, nil
}

func TestLockerRunsEachTickOnce(t *testing.T) {
	lock := &memLock{keys: map[string]bool{}}
	var mu sync.Mutex
	ticks := map[int64]int{}
	for range 3 {
		gesttest.Start(t, module(schedule.Config{Locker: lock}, schedule.Every(20*time.Millisecond, func(ctx context.Context) error {
			ec, _ := gest.FromContext(ctx)
			mu.Lock()
			ticks[ec.Raw().(time.Time).UnixNano()]++
			mu.Unlock()
			return nil
		})), quiet)
	}
	gesttest.Eventually(t, "five ticks", func() bool { mu.Lock(); defer mu.Unlock(); return len(ticks) >= 5 })
	mu.Lock()
	defer mu.Unlock()
	for at, n := range ticks {
		if n != 1 {
			t.Errorf("tick %d ran %d times", at, n)
		}
	}
}

func TestInvalidSchedules(t *testing.T) {
	nop := func(context.Context) error { return nil }
	for want, r := range map[string]gest.Route{
		"expected exactly 5 fields": schedule.Cron("nope", nop),
		"never fires":               schedule.Cron("0 0 30 2 *", nop),
		"not positive":              schedule.Every(0, nop),
	} {
		if err := gest.New(module(schedule.Config{}, r), quiet).Err(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
}
