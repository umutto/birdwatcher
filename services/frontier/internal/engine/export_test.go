package engine

import (
	"context"
	"time"
)

// DispatchNext exports the internal dispatchNext method for testing.
func (e *Engine) DispatchNext(ctx context.Context) (dispatched bool, nextDelay time.Duration, err error) {
	return e.dispatchNext(ctx)
}

// SetInflightTimeout overrides the inflight lease duration for testing.
func (e *Engine) SetInflightTimeout(d time.Duration) {
	e.inflightTimeout = d
}
