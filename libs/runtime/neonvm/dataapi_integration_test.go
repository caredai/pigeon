package neonvm

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/caredai/pigeon/libs/core"
)

// TestDataAPICluster runs the Data API runtime against a real cluster: a
// throwaway postgres:17 Pod stands in for the proxy, and the test waits
// for PostgREST's Deployment to become ready (its /ready probe passes only
// once it reached the database), rolls it for a schema reload and a new
// configuration, and removes it. It runs only with
// PIGEON_TEST_NEONVM_KUBECONFIG; both images must be pullable by the
// cluster, or present on the node PIGEON_TEST_DATA_API_NODE names
// (kubernetes.io/hostname), which then hosts both pods.
func TestDataAPICluster(t *testing.T) {
	kubeconfig := os.Getenv("PIGEON_TEST_NEONVM_KUBECONFIG")
	if kubeconfig == "" {
		t.Skip("PIGEON_TEST_NEONVM_KUBECONFIG is not set")
	}
	const (
		namespace = "default"
		pgName    = "pigeon-test-data-api-pg"
		branchID  = "01939a2c-0000-7000-8000-0000000da7a1"
	)
	dc, err := dynamicClient(kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	var nodeSelector map[string]string
	if n := os.Getenv("PIGEON_TEST_DATA_API_NODE"); n != "" {
		nodeSelector = map[string]string{"kubernetes.io/hostname": n}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	pods := dc.Resource(schema.GroupVersionResource{Version: "v1", Resource: "pods"}).Namespace(namespace)
	svcs := dc.Resource(ServiceGVR).Namespace(namespace)
	labels := map[string]any{"app": pgName}
	podSpec := map[string]any{
		"containers": []any{map[string]any{
			"name": "postgres", "image": "postgres:17", "imagePullPolicy": "IfNotPresent",
			"env":   []any{map[string]any{"name": "POSTGRES_PASSWORD", "value": "pigeon"}},
			"ports": []any{map[string]any{"containerPort": int64(5432)}},
		}},
	}
	if nodeSelector != nil {
		podSpec["nodeSelector"] = map[string]any{"kubernetes.io/hostname": nodeSelector["kubernetes.io/hostname"]}
	}
	for _, o := range []struct {
		ri interface {
			Create(context.Context, *unstructured.Unstructured, metav1.CreateOptions, ...string) (*unstructured.Unstructured, error)
		}
		obj map[string]any
	}{
		{pods, map[string]any{
			"apiVersion": "v1", "kind": "Pod",
			"metadata": map[string]any{"name": pgName, "labels": labels}, "spec": podSpec,
		}},
		{svcs, map[string]any{
			"apiVersion": "v1", "kind": "Service",
			"metadata": map[string]any{"name": pgName},
			"spec":     map[string]any{"selector": labels, "ports": []any{map[string]any{"port": int64(5432)}}},
		}},
	} {
		if _, err := o.ri.Create(ctx, &unstructured.Unstructured{Object: o.obj}, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_ = pods.Delete(context.Background(), pgName, metav1.DeleteOptions{})
		_ = svcs.Delete(context.Background(), pgName, metav1.DeleteOptions{})
	})

	r, err := NewDataAPI(dc, DataAPIConfig{Namespace: namespace, Instance: "pigeon-test", NodeSelector: nodeSelector})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.StopDataAPI(context.Background(), branchID) })
	launch := core.DataAPILaunch{
		ProjectID: "pigeon-test", BranchID: branchID,
		Config: map[string]string{
			"db-schemas": "public", "db-anon-role": "postgres", "jwt-role-claim-key": ".role",
			"server-port": "3000", "admin-server-port": "3001", "log-level": "info",
		},
		Secrets: map[string]string{
			"db-uri":     "postgres://postgres:pigeon@" + pgName + "." + namespace + ".svc:5432/postgres?sslmode=disable",
			"jwt-secret": `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"11qYAYKxCrfVS_7TyWQHOg7hcvPapiMlrwIaaPcHURo"}]}`,
		},
	}
	waitReady := func(what, hash string) core.DataAPIInstance {
		t.Helper()
		for {
			inst, err := r.InspectDataAPI(ctx, branchID)
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			if inst.Phase == core.ComputePhaseFailed {
				t.Fatalf("%s: failed: %s", what, inst.Error)
			}
			if inst.Phase == core.ComputePhaseRunning && inst.AdminAddr != "" && inst.Addr != "" && inst.ConfigHash == hash {
				return inst
			}
			select {
			case <-ctx.Done():
				t.Fatalf("%s: not ready: %+v", what, inst)
			case <-time.After(2 * time.Second):
			}
		}
	}

	start := time.Now()
	if _, err := r.ApplyDataAPI(ctx, launch); err != nil {
		t.Fatal(err)
	}
	inst := waitReady("apply", launch.Hash())
	t.Logf("ready after %v: %+v", time.Since(start).Round(time.Millisecond), inst)

	if err := r.ReloadDataAPISchema(ctx, branchID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	waitReady("reload", launch.Hash())

	launch.Config["db-max-rows"] = "100"
	if _, err := r.ApplyDataAPI(ctx, launch); err != nil {
		t.Fatal(err)
	}
	waitReady("new configuration", launch.Hash())
	list, err := r.ListDataAPIs(ctx)
	if err != nil || len(list) != 1 || list[0].BranchID != branchID {
		t.Fatalf("list: %+v %v", list, err)
	}

	if err := r.StopDataAPI(ctx, branchID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.InspectDataAPI(ctx, branchID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("after stop: %v", err)
	}
	for _, ri := range []interface {
		Get(context.Context, string, metav1.GetOptions, ...string) (*unstructured.Unstructured, error)
	}{r.services, r.secrets} {
		if _, err := ri.Get(ctx, r.name(branchID), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("after stop: %v", err)
		}
	}
}
