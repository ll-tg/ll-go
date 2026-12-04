package llgo

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestSchedulerRunsAndStops(t *testing.T) {
	s := &Scheduler{}
	var calls atomic.Int32
	s.Add(ScheduledTask{Every: 0, Run: func(context.Context) error { return nil }})
	s.Add(ScheduledTask{Every: 10 * time.Millisecond, Run: func(context.Context) error {
		calls.Add(1)
		return nil
	}})
	s.Add(ScheduledTask{Every: 10 * time.Millisecond})
	s.Start(context.Background())
	s.Start(context.Background())
	deadline := time.After(time.Second)
	for calls.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("scheduled callback did not run")
		case <-time.After(time.Millisecond):
		}
	}
	s.Stop()
	n := calls.Load()
	time.Sleep(25 * time.Millisecond)
	if calls.Load() != n {
		t.Fatal("callback ran after Stop returned")
	}
	s.Stop()
}

func TestSchedulerStopWaitsForActiveCallback(t *testing.T) {
	s := &Scheduler{}
	started := make(chan struct{})
	finished := make(chan struct{})
	s.Add(ScheduledTask{Every: time.Millisecond, Run: func(ctx context.Context) error {
		select {
		case <-started:
		default:
			close(started)
		}
		<-ctx.Done()
		close(finished)
		return nil
	}})
	s.Start(context.Background())
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("scheduled callback did not start")
	}
	s.Stop()
	select {
	case <-finished:
	default:
		t.Fatal("Stop returned before active callback completed")
	}
}
