package worknotify

import (
	"context"
	"testing"
	"time"
)

func TestHubCoalescesHintsAndKeepsKeysIndependent(t *testing.T) {
	var hub Hub
	a := hub.Listen("a")
	b := hub.Listen("b")
	hub.Notify("a")
	hub.Notify("a")
	select {
	case <-a:
	default:
		t.Fatal("a was not notified")
	}
	select {
	case <-a:
		t.Fatal("duplicate hint was not coalesced")
	default:
	}
	select {
	case <-b:
		t.Fatal("notification crossed keys")
	default:
	}
}

func TestWaiterCanBeInterruptedByHint(t *testing.T) {
	var hub Hub
	w := NewWaiter(hub.Listen("work"))
	defer w.Stop()
	w.Idle(time.Hour)
	hub.Notify("work")
	if !w.Wait(context.Background()) {
		t.Fatal("waiter did not receive hint")
	}
}

func TestWaiterHonorsCancellation(t *testing.T) {
	var hub Hub
	w := NewWaiter(hub.Listen("work"))
	defer w.Stop()
	w.Idle(time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if w.Wait(ctx) {
		t.Fatal("waiter ignored cancellation")
	}
}
