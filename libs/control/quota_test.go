package control_test

import (
	"context"
	"errors"
	"testing"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
)

func TestStorageQuotaEnforcement(t *testing.T) {
	ctx := context.Background()
	st := controltest.NewStore()
	svc := control.New(st, &controltest.Jobs{}, control.Config{RegionID: "local", RoleSecret: controltest.RoleSecret()})

	quota := int64(2 << 30) // 2 GiB = 2048 MiB
	res, err := svc.CreateProject(ctx, control.Idempotency{}, control.CreateProjectInput{
		Name:   "quota-proj",
		Limits: core.ProjectLimits{StorageQuotaBytes: quota},
	})
	if err != nil {
		t.Fatal(err)
	}
	st.FinishOperations()

	// ComputeConfig carries neon.max_cluster_size matching StorageQuotaBytes.
	rt := controltest.NewRuntime()
	computes := control.NewComputes(st, rt, control.ComputesConfig{SpecURL: "http://pigeon.test"})
	if _, err := computes.WakeCompute(ctx, res.Endpoint.ID); err != nil {
		t.Fatal(err)
	}
	ep, err := svc.GetEndpoint(ctx, res.Project.ID, res.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	cc, err := computes.ComputeConfig(ctx, ep.ComputeID)
	if err != nil {
		t.Fatal(err)
	}
	if cc.Settings["neon.max_cluster_size"] != "2048" {
		t.Errorf("neon.max_cluster_size = %q, want 2048", cc.Settings["neon.max_cluster_size"])
	}

	// Changing storage_quota_bytes pushes apply_config to running computes.
	newQuota := int64(1 << 30) // 1 GiB
	limits := res.Project.Limits
	limits.StorageQuotaBytes = newQuota
	upd, err := svc.UpdateProject(ctx, control.Idempotency{}, control.UpdateProjectInput{
		ProjectID: res.Project.ID,
		Limits:    &limits,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(upd.Operations) != 1 || upd.Operations[0].Action != core.ActionApplyConfig {
		t.Errorf("UpdateProject quota ops = %+v, want single apply_config", upd.Operations)
	}
	st.FinishOperations()

	// Exceeding the quota blocks CreateBranch, RestoreBranch, and CreateSnapshot.
	if err := st.InTx(ctx, func(tx core.Tx) error {
		return tx.SetProjectStorageUsed(ctx, res.Project.ID, newQuota)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateBranch(ctx, control.Idempotency{}, control.CreateBranchInput{
		ProjectID: res.Project.ID,
		Name:      "over-quota",
	}); !errors.Is(err, core.ErrLimitExceeded) {
		t.Errorf("CreateBranch over quota: %v, want ErrLimitExceeded", err)
	}
	if _, err := svc.CreateSnapshot(ctx, control.Idempotency{}, control.CreateSnapshotInput{
		ProjectID: res.Project.ID,
		BranchID:  res.Branch.ID,
		Name:      "snap-over-quota",
	}); !errors.Is(err, core.ErrLimitExceeded) {
		t.Errorf("CreateSnapshot over quota: %v, want ErrLimitExceeded", err)
	}
}
