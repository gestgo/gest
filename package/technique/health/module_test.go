package health

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/gestgo/gest/package/core/gest"
	"github.com/gestgo/gest/package/core/gest/gesttest"
)

func TestModule(t *testing.T) {
	ind := &stubIndicator{result: Up("db", nil)}
	app := gesttest.New(t, Module(func() []Indicator { return []Indicator{ind} }), gest.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if r, err := gesttest.Call[Report](app, "controller.Ready", nil); err != nil || r.Status != StatusOK {
		t.Errorf("ready = %+v %v", r, err)
	}
	ind.result = Down("db", context.DeadlineExceeded, nil)
	_, err := gesttest.Call[Report](app, "controller.Ready", nil)
	if e := gest.AsError(err); e.Code != gest.CodeUnavailable || e.Details.(Report).Error["db"] == nil {
		t.Errorf("unready = %+v", e)
	}
	if _, err := gesttest.Call[Report](app, "controller.Live", nil); err != nil {
		t.Errorf("live must not depend on indicators: %v", err)
	}
	ind.result = Up("db", nil)
	if err := app.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := gesttest.Call[Report](app, "controller.Ready", nil); err == nil {
		t.Error("still ready after shutdown began")
	}
}
