package factory

import (
	"context"
	"sync"
	"time"
)

// executionContext counts active work, not time spent waiting for a human reply.
type executionContext struct {
	context.Context
	mu        sync.Mutex
	cancel    context.CancelCauseFunc
	timer     *time.Timer
	remaining time.Duration
	started   time.Time
	pauses    int
}

type budgetKey struct{}

func budgetFrom(ctx context.Context) *executionContext {
	if b, ok := ctx.(*executionContext); ok {
		return b
	}
	b, _ := ctx.Value(budgetKey{}).(*executionContext)
	return b
}

func (b *executionContext) left() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pauses > 0 || b.Context.Err() != nil {
		return b.remaining
	}
	left := b.remaining - time.Since(b.started)
	if left < 0 {
		return 0
	}
	return left
}

func newExecutionContext(duration time.Duration) (*executionContext, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(context.Background())
	b := &executionContext{Context: ctx, cancel: cancel, remaining: duration, started: time.Now()}
	b.timer = time.AfterFunc(duration, func() {
		b.mu.Lock()
		b.remaining = 0
		cancel(context.DeadlineExceeded)
		b.mu.Unlock()
	})
	return b, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.Context.Err() == nil && b.pauses == 0 {
			b.remaining -= time.Since(b.started)
			if b.remaining < 0 {
				b.remaining = 0
			}
		}
		b.timer.Stop()
		cancel(context.Canceled)
	}
}

func (b *executionContext) Err() error {
	if b.Context.Err() == nil {
		return nil
	}
	return context.Cause(b.Context)
}

func (b *executionContext) pause() func() {
	b.mu.Lock()
	if b.Context.Err() != nil {
		b.mu.Unlock()
		return func() {}
	}
	if b.pauses == 0 {
		if !b.timer.Stop() {
			b.mu.Unlock()
			return func() {}
		}
		b.remaining -= time.Since(b.started)
	}
	b.pauses++
	b.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.pauses--
			if b.pauses != 0 || b.Context.Err() != nil {
				return
			}
			b.started = time.Now()
			b.timer.Reset(b.remaining)
		})
	}
}
