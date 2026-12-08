package docker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/caredai/pigeon/libs/core"
)

// Integration tests talk to the Docker daemon from the environment
// (DOCKER_HOST). They run only with PIGEON_TEST_DOCKER=1, never pull, and
// remove what they create.
//
//   - TestIntegrationDockerPlumbing needs a local image (default
//     postgres:18, override with PIGEON_TEST_DOCKER_IMAGE) that has no
//     compute_ctl, so starting fails and the cleanup path runs.
//   - TestIntegrationCompute needs a compute image built from ../neon
//     compute/compute-node.Dockerfile in PIGEON_TEST_COMPUTE_IMAGE.
func newIntegrationRuntime(t *testing.T, image string) (*Runtime, *client.Client) {
	t.Helper()
	if os.Getenv("PIGEON_TEST_DOCKER") != "1" {
		t.Skip("PIGEON_TEST_DOCKER not set")
	}
	instance := fmt.Sprintf("test-%d", time.Now().UnixNano())
	r, c, err := NewFromEnv(Config{Image: image, Instance: instance, NamePrefix: instance + "-", PublishPorts: true, StopTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		list, _ := r.ListComputes(ctx)
		for _, inst := range list {
			_ = r.StopCompute(ctx, inst.EndpointID)
		}
		_ = c.Close()
	})
	if _, err := c.ImageInspect(context.Background(), image); err != nil {
		t.Skipf("image %s not present locally: %v", image, err)
	}
	return r, c
}

func TestIntegrationDockerPlumbing(t *testing.T) {
	image := os.Getenv("PIGEON_TEST_DOCKER_IMAGE")
	if image == "" {
		image = "postgres:18"
	}
	r, _ := newIntegrationRuntime(t, image)
	ctx := context.Background()

	l := launch("ep-plumbing", "c1")
	l.Image = "pigeon-test/missing:none"
	if _, err := r.StartCompute(ctx, l); !errors.Is(err, core.ErrComputeUnavailable) {
		t.Fatalf("missing image: %v", err)
	}
	// The image has no compute_ctl: create succeeds, start fails, and the
	// container is removed again.
	if _, err := r.StartCompute(ctx, launch("ep-plumbing", "c1")); err == nil || !strings.Contains(err.Error(), "start") {
		t.Fatalf("start without compute_ctl: %v", err)
	}
	if _, err := r.InspectCompute(ctx, "ep-plumbing"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("container left behind: %v", err)
	}
	if list, err := r.ListComputes(ctx); err != nil || len(list) != 0 {
		t.Fatalf("list: %+v %v", list, err)
	}
	if err := r.StopCompute(ctx, "ep-plumbing"); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationCompute(t *testing.T) {
	image := os.Getenv("PIGEON_TEST_COMPUTE_IMAGE")
	if image == "" {
		t.Skip("PIGEON_TEST_COMPUTE_IMAGE not set")
	}
	r, _ := newIntegrationRuntime(t, image)
	ctx := context.Background()
	// No control plane listens on the spec URL; compute_ctl keeps retrying
	// the spec pull, which is enough to see it run.
	inst, err := r.StartCompute(ctx, launch("ep-compute", "c1"))
	if err != nil {
		t.Fatal(err)
	}
	if inst.Phase != core.ComputePhaseRunning || inst.PostgresAddr == "" || inst.HTTPAddr == "" || inst.StartedAt.IsZero() {
		t.Fatalf("started: %+v", inst)
	}
	again, err := r.StartCompute(ctx, launch("ep-compute", "c1"))
	if err != nil || again.PostgresAddr != inst.PostgresAddr {
		t.Fatalf("idempotent start: %+v %v", again, err)
	}
	list, err := r.ListComputes(ctx)
	if err != nil || len(list) != 1 || list[0].ComputeID != "c1" {
		t.Fatalf("list: %+v %v", list, err)
	}
	if err := r.StopCompute(ctx, "ep-compute"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.InspectCompute(ctx, "ep-compute"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("after stop: %v", err)
	}
}

// TestIntegrationDataAPI runs PostgREST (default DefaultDataAPIImage,
// override with PIGEON_TEST_POSTGREST_IMAGE) against an unreachable
// database: its admin server still answers /live, and SIGUSR1 does not
// stop it.
func TestIntegrationDataAPI(t *testing.T) {
	if os.Getenv("PIGEON_TEST_DOCKER") != "1" {
		t.Skip("PIGEON_TEST_DOCKER not set")
	}
	image := os.Getenv("PIGEON_TEST_POSTGREST_IMAGE")
	if image == "" {
		image = DefaultDataAPIImage
	}
	c, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ctx := context.Background()
	if _, err := c.ImageInspect(ctx, image); err != nil {
		t.Skipf("image %s not present locally: %v", image, err)
	}
	instance := fmt.Sprintf("test-%d", time.Now().UnixNano())
	r, err := NewDataAPI(c, DataAPIConfig{
		Image: image, Instance: instance, NamePrefix: instance + "-", PublishPorts: true, StopTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.StopDataAPI(context.Background(), "br-int") })
	inst, err := r.ApplyDataAPI(ctx, core.DataAPILaunch{
		ProjectID: "p1", BranchID: "br-int",
		Config: map[string]string{
			"db-anon-role": "anonymous", "server-port": "3000", "admin-server-port": "3001",
		},
		Secrets: map[string]string{"db-uri": "postgres://authenticator:pw@127.0.0.1:1/app", "jwt-secret": `{"keys":[]}`},
	})
	if err != nil {
		t.Fatal(err)
	}
	if inst.Phase != core.ComputePhaseRunning || inst.AdminAddr == "" {
		t.Fatalf("started: %+v", inst)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		resp, err := http.Get("http://" + inst.AdminAddr + "/live")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("postgrest not live: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err := r.ReloadDataAPISchema(ctx, "br-int"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if inst, err := r.InspectDataAPI(ctx, "br-int"); err != nil || inst.Phase != core.ComputePhaseRunning {
		t.Fatalf("after reload: %+v %v", inst, err)
	}
}
