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

func TestBotServeStartsAndStopsScheduler(t *testing.T) {
	bot, err := New(Config{
		Token: "test-token", Mode: "webhook", Listen: "127.0.0.1:0",
		Workers: 1, SpoolPath: "", DeadLetterPath: "",
	}, func(context.Context, Update, *Bot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	finished := make(chan struct{})
	if !bot.Scheduler().Add(ScheduledTask{Every: time.Millisecond, Run: func(ctx context.Context) error {
		select {
		case <-started:
		default:
			close(started)
		}
		<-ctx.Done()
		close(finished)
		return nil
	}}) {
		t.Fatal("scheduler rejected a valid pre-start task")
	}

	ctx, cancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() { serveDone <- bot.Serve(ctx) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("Bot.Serve did not start its scheduled callback")
	}
	if bot.Scheduler().Add(ScheduledTask{Every: time.Second, Run: func(context.Context) error { return nil }}) {
		cancel()
		t.Fatal("scheduler accepted a task after Bot.Serve started")
	}
	cancel()
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("Bot.Serve() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Bot.Serve did not finish after cancellation")
	}
	select {
	case <-finished:
	default:
		t.Fatal("Bot.Serve returned before its scheduled callback finished")
	}
}
