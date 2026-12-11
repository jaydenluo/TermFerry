package filesync

import (
	"context"
	"sync"
	"time"
)

// Operation controls cooperative pause and cancellation. A finite time budget
// only counts unpaused time.
type Operation struct {
	mu        sync.Mutex
	ctx       context.Context
	cancel    context.CancelCauseFunc
	resume    chan struct{}
	timer     *time.Timer
	deadline  time.Time
	remaining time.Duration
}

type operationKey struct{}

func NewOperation(budget time.Duration) (context.Context, *Operation) {
	ctx, cancel := context.WithCancelCause(context.Background())
	op := &Operation{ctx: ctx, cancel: cancel, remaining: budget}
	if budget > 0 {
		op.startTimer()
	}
	return context.WithValue(ctx, operationKey{}, op), op
}

func (op *Operation) startTimer() {
	op.deadline = time.Now().Add(op.remaining)
	op.timer = time.AfterFunc(max(0, op.remaining), func() {
		op.mu.Lock()
		defer op.mu.Unlock()
		if op.resume == nil && !time.Now().Before(op.deadline) {
			op.cancel(context.DeadlineExceeded)
		}
	})
}

func (op *Operation) Stop() {
	op.mu.Lock()
	defer op.mu.Unlock()
	if op.timer != nil {
		op.timer.Stop()
	}
	op.cancel(context.Canceled)
}

func (op *Operation) SetPaused(paused bool) bool {
	op.mu.Lock()
	defer op.mu.Unlock()
	if op.ctx.Err() != nil {
		return false
	}
	if paused && op.resume == nil {
		op.resume = make(chan struct{})
		if op.timer != nil {
			op.timer.Stop()
			op.remaining = time.Until(op.deadline)
		}
	} else if !paused && op.resume != nil {
		close(op.resume)
		op.resume = nil
		if op.timer != nil {
			op.startTimer()
		}
	}
	return true
}

// WithoutPause lets a file already dispatched finish while retaining cancellation.
func WithoutPause(ctx context.Context) context.Context {
	return context.WithValue(ctx, operationKey{}, (*Operation)(nil))
}

// Checkpoint waits for resume or cancellation before starting the next unit of work.
func Checkpoint(ctx context.Context) error {
	op, _ := ctx.Value(operationKey{}).(*Operation)
	if op == nil {
		return ctx.Err()
	}
	for {
		op.mu.Lock()
		resume := op.resume
		op.mu.Unlock()
		if resume == nil {
			return ctx.Err()
		}
		select {
		case <-resume:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
