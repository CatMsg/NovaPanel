package cronjob

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/robfig/cron/v3"
)

func TestSchedulerSkipsOverlappingJobRuns(t *testing.T) {
	scheduler := newScheduler(time.UTC)
	release := make(chan struct{})
	started := make(chan struct{}, 8)
	var calls atomic.Int32
	var active atomic.Int32
	var maxActive atomic.Int32

	job := cron.FuncJob(func() {
		calls.Add(1)
		current := active.Add(1)
		for previous := maxActive.Load(); current > previous; previous = maxActive.Load() {
			if maxActive.CompareAndSwap(previous, current) {
				break
			}
		}
		started <- struct{}{}
		<-release
		active.Add(-1)
	})
	if _, err := scheduler.AddJob("@every 5ms", job); err != nil {
		t.Fatal(err)
	}
	scheduler.Start()
	select {
	case <-started:
	case <-time.After(time.Second):
		close(release)
		scheduler.Stop()
		t.Fatal("scheduled job did not start")
	}

	// Keep the first invocation blocked across multiple scheduler ticks.
	time.Sleep(50 * time.Millisecond)
	callCountWhileBlocked := calls.Load()
	close(release)
	ctx := scheduler.Stop()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("scheduler did not stop after the running job completed")
	}

	if callCountWhileBlocked != 1 {
		t.Fatalf("job ran %d times while its first invocation was blocked; want 1", callCountWhileBlocked)
	}
	if got := maxActive.Load(); got != 1 {
		t.Fatalf("maximum concurrent executions = %d, want 1", got)
	}
}
