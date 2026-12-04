package llgo

import (
	"context"
	"sync"
	"time"
)

// ScheduledTask runs periodically after Every elapses. Invalid tasks are ignored.
type ScheduledTask struct {
	Every time.Duration
	Run   func(context.Context) error
}

// Scheduler runs registered tasks concurrently at fixed intervals. Tasks should
// be added before Start; Stop cancels callbacks and waits for them to return.
type Scheduler struct {
	mu      sync.Mutex
	tasks   []ScheduledTask
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	started bool
}

// Add registers a task when its interval and callback are valid.
func (s *Scheduler) Add(task ScheduledTask) bool {
	if s == nil || task.Every <= 0 || task.Run == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return false
	}
	s.tasks = append(s.tasks, task)
	return true
}

// Start starts all registered tasks. Calling Start more than once while
// running has no effect. Each task's first invocation occurs after its interval.
func (s *Scheduler) Start(parent context.Context) {
	if s == nil {
		return
	}
	if parent == nil {
		parent = context.Background()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	s.cancel = cancel
	s.started = true
	for _, task := range s.tasks {
		task := task
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			ticker := time.NewTicker(task.Every)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					_ = task.Run(ctx)
				}
			}
		}()
	}
}

// Stop cancels tasks and waits for active callbacks to finish. It is safe to
// call repeatedly and the scheduler can be started again after it returns.
func (s *Scheduler) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return
	}
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
	s.mu.Lock()
	s.cancel = nil
	s.started = false
	s.mu.Unlock()
}
