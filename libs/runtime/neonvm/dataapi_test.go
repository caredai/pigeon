package neonvm

import (
	"context"
	"errors"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/caredai/pigeon/libs/core"
)

func newDataAPIRuntime(t *testing.T) (*DataAPIRuntime, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	fc := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		DeploymentGVR: "DeploymentList", ServiceGVR: "ServiceList", SecretGVR: "SecretList",
	})
	r, err := NewDataAPI(fc, DataAPIConfig{Namespace: ns, NodeSelector: map[string]string{"pool": "api"}})
	if err != nil {
		t.Fatal(err)
	}
	r.now = func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) }
	return r, fc
}

func dataAPILaunch(maxRows string) core.DataAPILaunch {
	return core.DataAPILaunch{
		ProjectID: "proj", BranchID: "br-a",
		Config:  map[string]string{"db-anon-role": "anonymous", "db-max-rows": maxRows},
		Secrets: map[string]string{"db-uri": "postgres://authenticator:pw@proxy:5432/app", "jwt-secret": `{"keys":[]}`},
	}
}

func hashOf(l core.DataAPILaunch) string { return l.Hash() }

func getObj(t *testing.T, fc *dynamicfake.FakeDynamicClient, gvr schema.GroupVersionResource, name string) *unstructured.Unstructured {
	t.Helper()
	u, err := fc.Resource(gvr).Namespace(ns).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func setDeploymentStatus(t *testing.T, fc *dynamicfake.FakeDynamicClient, status map[string]any) {
	t.Helper()
	u := getObj(t, fc, DeploymentGVR, "data-api-br-a")
	u.Object["status"] = status
	if _, err := fc.Resource(DeploymentGVR).Namespace(ns).Update(context.Background(), u, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestDataAPIKubernetes(t *testing.T) {
	r, fc := newDataAPIRuntime(t)
	ctx := context.Background()

	if _, err := r.InspectDataAPI(ctx, "br-a"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("inspect before apply: %v", err)
	}
	inst, err := r.ApplyDataAPI(ctx, dataAPILaunch("100"))
	if err != nil {
		t.Fatal(err)
	}
	if inst.Phase != core.ComputePhasePending || inst.Addr != "" || inst.ConfigHash != hashOf(dataAPILaunch("100")) {
		t.Fatalf("created: %+v", inst)
	}
	sec := getObj(t, fc, SecretGVR, "data-api-br-a")
	data, _, _ := unstructured.NestedStringMap(sec.Object, "stringData")
	if data["PGRST_DB_MAX_ROWS"] != "100" || data["PGRST_DB_URI"] == "" || data["PGRST_JWT_SECRET"] != `{"keys":[]}` {
		t.Fatalf("secret: %v", data)
	}
	svc := getObj(t, fc, ServiceGVR, "data-api-br-a")
	if sel, _, _ := unstructured.NestedStringMap(svc.Object, "spec", "selector"); sel[LabelBranch] != "br-a" || sel[LabelDataAPIInstance] != "default" {
		t.Fatalf("service selector: %v", sel)
	}
	dep := getObj(t, fc, DeploymentGVR, "data-api-br-a")
	if ns, _, _ := unstructured.NestedStringMap(dep.Object, "spec", "template", "spec", "nodeSelector"); ns["pool"] != "api" {
		t.Fatalf("node selector: %v", ns)
	}
	containers, _, _ := unstructured.NestedSlice(dep.Object, "spec", "template", "spec", "containers")
	if c := containers[0].(map[string]any); c["image"] != DefaultDataAPIImage {
		t.Fatalf("container: %v", c)
	}

	setDeploymentStatus(t, fc, map[string]any{
		"observedGeneration": int64(0), "replicas": int64(1), "updatedReplicas": int64(1),
		"readyReplicas": int64(1), "availableReplicas": int64(1),
	})
	inst, err = r.InspectDataAPI(ctx, "br-a")
	if err != nil || inst.Phase != core.ComputePhaseRunning || inst.Addr != "data-api-br-a.computes.svc:3000" ||
		inst.AdminAddr != "data-api-br-a.computes.svc:3001" || inst.ProjectID != "proj" {
		t.Fatalf("running: %+v %v", inst, err)
	}

	// Unchanged: nothing is written.
	fc.ClearActions()
	if _, err := r.ApplyDataAPI(ctx, dataAPILaunch("100")); err != nil {
		t.Fatal(err)
	}
	for _, a := range fc.Actions() {
		if a.GetVerb() != "get" {
			t.Fatalf("unchanged apply wrote: %v", a)
		}
	}
	// Changed: the Secret and the pod template change.
	if _, err := r.ApplyDataAPI(ctx, dataAPILaunch("200")); err != nil {
		t.Fatal(err)
	}
	sec = getObj(t, fc, SecretGVR, "data-api-br-a")
	if data, _, _ := unstructured.NestedStringMap(sec.Object, "stringData"); data["PGRST_DB_MAX_ROWS"] != "200" {
		t.Fatalf("secret after change: %v", data)
	}
	dep = getObj(t, fc, DeploymentGVR, "data-api-br-a")
	if h, _, _ := unstructured.NestedString(dep.Object, "spec", "template", "metadata", "annotations", AnnotationConfigHash); h != hashOf(dataAPILaunch("200")) {
		t.Fatalf("template hash: %q", h)
	}

	if err := r.ReloadDataAPISchema(ctx, "br-a"); err != nil {
		t.Fatal(err)
	}
	dep = getObj(t, fc, DeploymentGVR, "data-api-br-a")
	if at, _, _ := unstructured.NestedString(dep.Object, "spec", "template", "metadata", "annotations", AnnotationReloadedAt); at != "2026-12-08T12:00:00Z" {
		t.Fatalf("reloaded at: %q", at)
	}

	setDeploymentStatus(t, fc, map[string]any{
		"replicas": int64(1), "readyReplicas": int64(0),
		"conditions": []any{map[string]any{"type": "Progressing", "status": "False", "reason": "ProgressDeadlineExceeded", "message": "too slow"}},
	})
	if inst, _ := r.InspectDataAPI(ctx, "br-a"); inst.Phase != core.ComputePhaseFailed || inst.Error != "too slow" || inst.Addr != "" {
		t.Fatalf("failed: %+v", inst)
	}

	list, err := r.ListDataAPIs(ctx)
	if err != nil || len(list) != 1 || list[0].BranchID != "br-a" {
		t.Fatalf("list: %+v %v", list, err)
	}
	// Without its Deployment, the branch's Secret and Service still list
	// it, so the reaper finds them.
	if err := fc.Resource(DeploymentGVR).Namespace(ns).Delete(ctx, "data-api-br-a", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	list, err = r.ListDataAPIs(ctx)
	if err != nil || len(list) != 1 || list[0].BranchID != "br-a" || list[0].ProjectID != "proj" || list[0].ConfigHash != "" ||
		list[0].Phase != core.ComputePhasePending {
		t.Fatalf("list without deployment: %+v %v", list, err)
	}
	if err := r.StopDataAPI(ctx, "br-a"); err != nil {
		t.Fatal(err)
	}
	for _, gvr := range []schema.GroupVersionResource{DeploymentGVR, ServiceGVR, SecretGVR} {
		if _, err := fc.Resource(gvr).Namespace(ns).Get(ctx, "data-api-br-a", metav1.GetOptions{}); err == nil {
			t.Fatalf("%s left after stop", gvr.Resource)
		}
	}
	if err := r.StopDataAPI(ctx, "br-a"); err != nil {
		t.Fatalf("stop twice: %v", err)
	}
	if err := r.ReloadDataAPISchema(ctx, "br-a"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("reload after stop: %v", err)
	}
}
