package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/riverqueue/river"
)

// QueuePeriodic is the River queue that runs periodic tasks.
const QueuePeriodic = "periodic"

// MinPeriodicInterval is the shortest interval of a periodic task: River's
// unique-by-period window cannot be shorter.
const MinPeriodicInterval = time.Second

// PeriodicTask is background work run every Interval, such as the compute
// sweeps (architecture §4.4). River's elected leader enqueues it, so one
// run happens per interval across all worker processes, not one per
// process. A run is not retried: the next interval is the retry. Run must
// be safe to repeat and to overlap with a run on another process.
type PeriodicTask struct {
	// Name identifies the task; it must be unique within a Client.
	Name     string
	Interval time.Duration
	Run      func(ctx context.Context) error
}

// PeriodicArgs is the River job that runs one periodic task.
type PeriodicArgs struct {
	Task string `json:"task" river:"unique"`
}

// Kind implements river.JobArgs.
func (PeriodicArgs) Kind() string { return "periodic" }

// periodicWorker runs PeriodicArgs jobs.
type periodicWorker struct {
	river.WorkerDefaults[PeriodicArgs]
	tasks   map[string]PeriodicTask
	timeout time.Duration
}

func (w *periodicWorker) Work(ctx context.Context, job *river.Job[PeriodicArgs]) error {
	t, ok := w.tasks[job.Args.Task]
	if !ok {
		return river.JobCancel(fmt.Errorf("jobs: unknown periodic task %q", job.Args.Task))
	}
	if err := t.Run(ctx); err != nil {
		return fmt.Errorf("jobs: periodic task %s: %w", t.Name, err)
	}
	return nil
}

func (w *periodicWorker) Timeout(*river.Job[PeriodicArgs]) time.Duration { return w.timeout }

// periodicJobs validates tasks and returns their worker and River schedules.
func periodicJobs(tasks []PeriodicTask, timeout time.Duration) (*periodicWorker, []*river.PeriodicJob, error) {
	w := &periodicWorker{tasks: make(map[string]PeriodicTask, len(tasks)), timeout: timeout}
	jobs := make([]*river.PeriodicJob, 0, len(tasks))
	for _, t := range tasks {
		switch {
		case t.Name == "" || t.Run == nil:
			return nil, nil, errors.New("jobs: a periodic task needs a name and a function")
		case t.Interval < MinPeriodicInterval:
			return nil, nil, fmt.Errorf("jobs: periodic task %s: interval %s is under %s", t.Name, t.Interval, MinPeriodicInterval)
		}
		if _, dup := w.tasks[t.Name]; dup {
			return nil, nil, fmt.Errorf("jobs: duplicate periodic task %s", t.Name)
		}
		w.tasks[t.Name] = t
		opts := periodicInsertOpts(t.Interval)
		args := PeriodicArgs{Task: t.Name}
		jobs = append(jobs, river.NewPeriodicJob(
			river.PeriodicInterval(t.Interval),
			func() (river.JobArgs, *river.InsertOpts) { return args, &opts },
			&river.PeriodicJobOpts{ID: t.Name, RunOnStart: true},
		))
	}
	return w, jobs, nil
}

// periodicInsertOpts makes at most one job per task and interval, so a
// leader change or RunOnStart cannot double a run within the window. A run
// that outlasts its interval may overlap the next one.
func periodicInsertOpts(interval time.Duration) river.InsertOpts {
	return river.InsertOpts{
		Queue:       QueuePeriodic,
		MaxAttempts: 1,
		UniqueOpts:  river.UniqueOpts{ByArgs: true, ByPeriod: interval},
	}
}
