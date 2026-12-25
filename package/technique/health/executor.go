package health

import (
	"context"
	"sync/atomic"
)

// Executor runs indicators.
type Executor struct {
	indicators     []Indicator
	isShuttingDown atomic.Bool
}

// NewExecutor creates an Executor.
func NewExecutor(indicators ...Indicator) *Executor {
	return &Executor{indicators: indicators}
}

// MarkShuttingDown makes every later report unhealthy.
func (e *Executor) MarkShuttingDown() {
	e.isShuttingDown.Store(true)
}

// Execute runs the indicators and combines their results.
func (e *Executor) Execute(ctx context.Context) Report {
	if e.isShuttingDown.Load() {
		return Report{
			Status:  StatusShuttingDown,
			Details: make(map[string]any),
		}
	}

	report := Report{
		Status:  StatusOK,
		Info:    make(map[string]any),
		Error:   make(map[string]any),
		Details: make(map[string]any),
	}

	for _, ind := range e.indicators {
		result := ind.Check(ctx)
		detail := buildDetail(result)
		report.Details[result.Key] = detail

		if result.Up {
			report.Info[result.Key] = detail
		} else {
			report.Error[result.Key] = detail
			report.Status = StatusError
		}
	}

	return report
}

func buildDetail(r IndicatorResult) map[string]any {
	d := make(map[string]any)
	for k, v := range r.Details {
		d[k] = v
	}
	if r.Error != "" {
		d["error"] = r.Error
	}
	return d
}
