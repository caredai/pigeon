package jobs

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

func TestPeriodicConfig(t *testing.T) {
	run := func(context.Context) error { return nil }
	for name, tasks := range map[string][]PeriodicTask{
		"name":      {{Interval: time.Minute, Run: run}},
		"function":  {{Name: "a", Interval: time.Minute}},
		"interval":  {{Name: "a", Interval: time.Millisecond, Run: run}},
		"duplicate": {{Name: "a", Interval: time.Minute, Run: run}, {Name: "a", Interval: time.Minute, Run: run}},
	} {
		if _, err := New(nil, nil, Config{Periodic: tasks}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	opts := periodicInsertOpts(time.Minute)
	if opts.Queue != QueuePeriodic || opts.MaxAttempts != 1 || !opts.UniqueOpts.ByArgs || opts.UniqueOpts.ByPeriod != time.Minute {
		t.Fatalf("insert opts %+v", opts)
	}
}

func TestPeriodicWorker(t *testing.T) {
	boom := errors.New("boom")
	w, sched, err := periodicJobs([]PeriodicTask{
		{Name: "ok", Interval: time.Minute, Run: func(context.Context) error { return nil }},
		{Name: "bad", Interval: time.Minute, Run: func(context.Context) error { return boom }},
	}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(sched) != 2 {
		t.Fatalf("%d schedules", len(sched))
	}
	job := func(task string) *river.Job[PeriodicArgs] {
		return &river.Job[PeriodicArgs]{JobRow: &rivertype.JobRow{Attempt: 1}, Args: PeriodicArgs{Task: task}}
	}
	ctx := context.Background()
	if err := w.Work(ctx, job("ok")); err != nil {
		t.Fatal(err)
	}
	if err := w.Work(ctx, job("bad")); !errors.Is(err, boom) {
		t.Fatalf("bad: %v", err)
	}
	if err := w.Work(ctx, job("gone")); err == nil || !strings.Contains(err.Error(), "unknown periodic task") {
		t.Fatalf("unknown: %v", err)
	}
	if w.Timeout(job("ok")) != time.Second {
		t.Fatal("timeout")
	}
}

func TestIntegrationPeriodic(t *testing.T) {
	pool, schema := newPool(t)
	ctx := context.Background()
	var runs atomic.Int32
	// Periodic tasks alone need no store.
	c, err := New(pool, nil, Config{Schema: schema, Periodic: []PeriodicTask{{
		Name: "tick", Interval: time.Second,
		Run: func(context.Context) error { runs.Add(1); return nil },
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.Stop(sctx); err != nil {
			t.Error(err)
		}
	})
	// RunOnStart runs it once the client is elected leader, then every
	// interval.
	waitFor(t, func() bool { return runs.Load() >= 2 })
}
