package health

import "errors"

// Status is the overall result.
type Status string

// Possible statuses.
const (
	StatusOK           Status = "ok"
	StatusError        Status = "error"
	StatusShuttingDown Status = "shutting_down"
)

// IndicatorResult is the result of one Indicator.
type IndicatorResult struct {
	Key     string
	Up      bool
	Details map[string]any
	Error   string
}

// Report combines the results of all indicators.
type Report struct {
	Status  Status         `json:"status"`
	Info    map[string]any `json:"info,omitempty"`
	Error   map[string]any `json:"error,omitempty"`
	Details map[string]any `json:"details"`
}

// ErrUnhealthy is returned with the report of a failed check.
var ErrUnhealthy = errors.New("health check failed")
