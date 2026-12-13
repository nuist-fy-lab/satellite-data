// Package worknotify routes process-local hints for durable work queues.
// A hint means "check the database". It never grants ownership of a job.
package worknotify

import (
	"context"
	"sync"
	"time"
)

// Hub is owned by a store. Only consumers register keys (a finite set of
// providers or phases). Multiple workers on one key compete for the same hint.
type Hub struct {
	boxes sync.Map
}

func (h *Hub) Listen(key string) <-chan struct{} {
	box, _ := h.boxes.LoadOrStore(key, make(chan struct{}, 1))
	return box.(chan struct{})
}

// Notify never blocks the writer. Before startup the initial scan covers
// unobserved commits. During normal operation a pending hint covers a burst.
func (h *Hub) Notify(key string) {
	if box, ok := h.boxes.Load(key); ok {
		select {
		case box.(chan struct{}) <- struct{}{}:
		default:
		}
	}
}

// Waiter belongs to one worker. Only idle waits are interruptible by hints:
// cooldowns and error backoff must survive even a continuous stream of work.
type Waiter struct {
	timer *time.Timer
	inbox <-chan struct{}
	wake  <-chan struct{}
}

func NewWaiter(inbox <-chan struct{}) *Waiter {
	return &Waiter{timer: time.NewTimer(0), inbox: inbox}
}

func (w *Waiter) Wait(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-w.wake:
	case <-w.timer.C:
	}
	return ctx.Err() == nil
}

func (w *Waiter) Stop() { w.timer.Stop() }
func (w *Waiter) Reset(delay time.Duration) {
	w.wake = nil
	w.timer.Reset(delay)
}

func (w *Waiter) Idle(fallback time.Duration) {
	w.wake = w.inbox
	w.timer.Reset(fallback)
}
