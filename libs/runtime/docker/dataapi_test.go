package docker

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/caredai/pigeon/libs/core"
)

const testPostgREST = "postgrest/postgrest:test"

func dataAPILaunch(maxRows string) core.DataAPILaunch {
	return core.DataAPILaunch{
		ProjectID: "p1", BranchID: "br-1",
		Config:  map[string]string{"db-anon-role": "anonymous", "db-max-rows": maxRows},
		Secrets: map[string]string{"db-uri": "postgres://authenticator:pw@proxy:5432/app", "jwt-secret": `{"keys":[]}`},
	}
}

func TestDataAPIRuntime(t *testing.T) {
	f := newFakeAPI(testImage, testPostgREST)
	computes := newRuntime(t, f, Config{Network: "pigeon-dev"})
	r, err := NewDataAPI(f, DataAPIConfig{Image: testPostgREST, Network: "pigeon-dev"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if _, err := r.InspectDataAPI(ctx, "br-1"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("inspect before apply: %v", err)
	}
	inst, err := r.ApplyDataAPI(ctx, dataAPILaunch("100"))
	if err != nil {
		t.Fatal(err)
	}
	if inst.Phase != core.ComputePhaseRunning || inst.Addr != "172.18.0.2:3000" || inst.AdminAddr != "172.18.0.2:3001" ||
		inst.BranchID != "br-1" || inst.ProjectID != "p1" || inst.ConfigHash != hashOf(dataAPILaunch("100")) {
		t.Fatalf("instance: %+v", inst)
	}
	c := f.find("pigeon-data-api-br-1")
	if c == nil {
		t.Fatal("no container")
	}
	for _, want := range []string{
		"PGRST_DB_ANON_ROLE=anonymous", "PGRST_DB_MAX_ROWS=100",
		"PGRST_DB_URI=postgres://authenticator:pw@proxy:5432/app", `PGRST_JWT_SECRET={"keys":[]}`,
	} {
		if !slices.Contains(c.Config.Env, want) {
			t.Errorf("env lacks %s: %v", want, c.Config.Env)
		}
	}
	// Data API containers are not computes.
	if cs, err := computes.ListComputes(ctx); err != nil || len(cs) != 0 {
		t.Fatalf("computes: %+v %v", cs, err)
	}

	// The same launch keeps the container; another replaces it.
	f.callLog()
	if _, err := r.ApplyDataAPI(ctx, dataAPILaunch("100")); err != nil {
		t.Fatal(err)
	}
	if calls := f.callLog(); len(calls) != 0 {
		t.Fatalf("unchanged apply: %v", calls)
	}
	inst, err = r.ApplyDataAPI(ctx, dataAPILaunch("200"))
	if err != nil {
		t.Fatal(err)
	}
	if calls := f.callLog(); len(calls) != 4 || calls[0] != "stop c001 timeout=10" {
		t.Fatalf("changed apply: %v", calls)
	}
	if inst.ConfigHash != hashOf(dataAPILaunch("200")) {
		t.Fatalf("hash: %+v", inst)
	}

	if err := r.ReloadDataAPISchema(ctx, "br-1"); err != nil {
		t.Fatal(err)
	}
	if calls := f.callLog(); len(calls) != 1 || calls[0] != "kill pigeon-data-api-br-1 SIGUSR1" {
		t.Fatalf("reload: %v", calls)
	}
	list, err := r.ListDataAPIs(ctx)
	if err != nil || len(list) != 1 || list[0].BranchID != "br-1" {
		t.Fatalf("list: %+v %v", list, err)
	}

	f.exit("pigeon-data-api-br-1", 1, false)
	if inst, _ := r.InspectDataAPI(ctx, "br-1"); inst.Phase != core.ComputePhaseFailed || inst.Addr != "" {
		t.Fatalf("exited: %+v", inst)
	}

	if err := r.StopDataAPI(ctx, "br-1"); err != nil {
		t.Fatal(err)
	}
	if err := r.StopDataAPI(ctx, "br-1"); err != nil {
		t.Fatalf("stop twice: %v", err)
	}
	if err := r.ReloadDataAPISchema(ctx, "br-1"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("reload after stop: %v", err)
	}
}

func TestDataAPIRuntimeMissingImage(t *testing.T) {
	r, err := NewDataAPI(newFakeAPI(), DataAPIConfig{Image: testPostgREST})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.ApplyDataAPI(context.Background(), dataAPILaunch("1")); !errors.Is(err, core.ErrComputeUnavailable) {
		t.Fatalf("missing image: %v", err)
	}
}

func hashOf(l core.DataAPILaunch) string { return l.Hash() }
