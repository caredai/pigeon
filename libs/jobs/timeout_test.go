package jobs

import (
	"testing"
	"time"

	"github.com/riverqueue/river"

	"github.com/caredai/pigeon/libs/core"
)

func TestActionTimeouts(t *testing.T) {
	w := &operationWorker{r: &runner{cfg: Config{
		JobTimeout:     10 * time.Minute,
		ActionTimeouts: map[core.OperationAction]time.Duration{core.ActionAnonymizeBranch: time.Hour},
	}}}
	job := func(a core.OperationAction) *river.Job[OperationArgs] {
		return &river.Job[OperationArgs]{Args: OperationArgs{Action: a}}
	}
	if d := w.Timeout(job(core.ActionAnonymizeBranch)); d != time.Hour {
		t.Errorf("anonymize_branch: %s", d)
	}
	if d := w.Timeout(job(core.ActionStartCompute)); d != 10*time.Minute {
		t.Errorf("start_compute: %s", d)
	}
}
