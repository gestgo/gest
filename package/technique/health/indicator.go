package health

import "context"

// Indicator checks one dependency. Check must respect ctx.
type Indicator interface {
	Check(ctx context.Context) IndicatorResult
}
