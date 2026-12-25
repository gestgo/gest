package zap

import (
	"go.uber.org/zap/zapcore"

	"github.com/gestgo/gest/package/common/log/core"
)

// coreToZapLevel converts our core.Level to zapcore.Level
func coreToZapLevel(level core.Level) zapcore.Level {
	switch level {
	case core.DebugLevel:
		return zapcore.DebugLevel
	case core.InfoLevel:
		return zapcore.InfoLevel
	case core.WarnLevel:
		return zapcore.WarnLevel
	case core.ErrorLevel:
		return zapcore.ErrorLevel
	case core.DPanicLevel:
		return zapcore.DPanicLevel
	case core.PanicLevel:
		return zapcore.PanicLevel
	case core.FatalLevel:
		return zapcore.FatalLevel
	default:
		return zapcore.InfoLevel
	}
}
