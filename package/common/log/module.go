package log

import (
	"go.uber.org/fx"

	"github.com/gestgo/gest/package/common/log/adapter/zap"
	"github.com/gestgo/gest/package/common/log/core"
)

// Module provides a core.ISugaredLogger to an Fx application. To log a gest
// application's own messages through zap, pass zap.NewSlog to gest.WithLogger.
func Module(cfg zap.Config) fx.Option {
	return fx.Module("gestlog",
		fx.Provide(func() (core.ISugaredLogger, error) { return zap.NewWithConfig(cfg) }),
	)
}
