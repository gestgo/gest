package health

import "context"

// Service reports the health of the application.
type Service struct {
	executor *Executor
	logger   Logger
}

// NewService creates a Service. logger may be nil.
func NewService(executor *Executor, logger Logger) *Service {
	return &Service{executor: executor, logger: logger}
}

// Check runs the indicators. It returns ErrUnhealthy with the report when one fails.
func (s *Service) Check(ctx context.Context) (Report, error) {
	report := s.executor.Execute(ctx)
	if report.Status != StatusOK {
		if s.logger != nil {
			s.logger.Error("health check failed", "status", report.Status, "errors", report.Error)
		}
		return report, ErrUnhealthy
	}
	return report, nil
}

// MarkShuttingDown makes every later check fail.
func (s *Service) MarkShuttingDown() {
	s.executor.MarkShuttingDown()
}
