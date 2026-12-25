package health

// Logger receives failed checks. *slog.Logger implements it.
type Logger interface {
	Info(msg string, args ...any)
	Error(msg string, args ...any)
}
