package neonvm

// Live resizing. NeonVM fixes a VM's hotplug range at creation: the
// admission webhook refuses changes to spec.guest.cpus.{min,max} and
// spec.guest.memorySlots.{min,max}
// (neonvm/apis/neonvm/v1/virtualmachine_webhook.go, ValidateUpdate). What
// the autoscaler-agent scales between is the autoscaling.neon.tech/bounds
// annotation, which overrides those fields (pkg/api/vminfo.go,
// extractVmInfoGeneric and applyBounds) and which the agent re-reads on
// every VM update (pkg/agent/watch.go, UpdateFunc). So the control plane
// resizes a running autoscaled VM by rewriting the annotation within the
// VM's spec range; the agent then clamps its target into the new bounds
// (pkg/agent/core/state.go, desiredResourcesFromMetricsOrRequestedUpscaling),
// asks vm-monitor before a downscale, and patches spec.guest.cpus.use,
// spec.guest.memorySlots.use and spec.targetRevision together
// (pkg/agent/runner.go, doNeonVMRequest).
//
// spec.targetRevision belongs to the agent: its revision source numbers
// the revisions it writes and expects to observe only those
// (pkg/agent/core/revsource/revsource.go, Observe), so Pigeon never writes
// it. The NeonVM controller copies it to status.currentRevision once the
// VM is back in phase Running with the change applied
// (pkg/neonvm/controllers/vm_controller.go, propagateRevision). Pigeon
// takes a resize as acknowledged when the used resources lie within the
// new bounds, the VM is not scaling, and status.currentRevision equals
// spec.targetRevision (ComputeInstance.Resizing is false). Paths and
// functions refer to ../neon-autoscaling at 618e9f5c (2026-12-08).

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
)

// scalingBounds is the autoscaling.neon.tech/bounds annotation
// (pkg/api/vminfo.go, ScalingBounds): resource quantities, which Pigeon
// writes as millicores and bytes.
type scalingBounds struct {
	Min resourceBounds `json:"min"`
	Max resourceBounds `json:"max"`
}

type resourceBounds struct {
	CPU string `json:"cpu"`
	Mem string `json:"mem"`
}

func boundsAnnotation(b computeplan.Bounds) (string, error) {
	out, err := json.Marshal(scalingBounds{
		Min: resourceBounds{CPU: milliCPU(b.Min), Mem: strconv.FormatInt(b.Min.RAMBytes(), 10)},
		Max: resourceBounds{CPU: milliCPU(b.Max), Mem: strconv.FormatInt(b.Max.RAMBytes(), 10)},
	})
	return string(out), err
}

// vmBounds are the bounds a VM runs with: its bounds annotation, or the
// spec's memory slots when it has none (a fixed-size compute).
func vmBounds(u *unstructured.Unstructured) (computeplan.Bounds, bool) {
	if s, ok := u.GetAnnotations()[AnnotationBounds]; ok {
		var sb scalingBounds
		if json.Unmarshal([]byte(s), &sb) != nil {
			return computeplan.Bounds{}, false
		}
		lo, err1 := resource.ParseQuantity(sb.Min.Mem)
		hi, err2 := resource.ParseQuantity(sb.Max.Mem)
		if err1 != nil || err2 != nil {
			return computeplan.Bounds{}, false
		}
		return computeplan.Bounds{Min: bytesToCU(lo.Value()), Max: bytesToCU(hi.Value())}, true
	}
	lo, hi, size, ok := specSlots(u)
	if !ok {
		return computeplan.Bounds{}, false
	}
	return computeplan.Bounds{Min: bytesToCU(lo * size), Max: bytesToCU(hi * size)}, true
}

func bytesToCU(b int64) computeplan.CU { return computeplan.CU(float64(b) / computeplan.RAMPerCU) }

// specSlots are the VM's spec.guest.memorySlots min and max and its slot
// size in bytes.
func specSlots(u *unstructured.Unstructured) (lo, hi, size int64, ok bool) {
	lo, ok1 := nestedInt(u, "spec", "guest", "memorySlots", "min")
	hi, ok2 := nestedInt(u, "spec", "guest", "memorySlots", "max")
	s, _, _ := unstructured.NestedString(u.Object, "spec", "guest", "memorySlotSize")
	q, err := resource.ParseQuantity(s)
	if !ok1 || !ok2 || err != nil {
		return 0, 0, 0, false
	}
	return lo, hi, q.Value(), true
}

// nestedInt reads an integer field, which JSON decoding may have made an
// int64 or a float64.
func nestedInt(u *unstructured.Unstructured, path ...string) (int64, bool) {
	v, ok, _ := unstructured.NestedFieldNoCopy(u.Object, path...)
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case float64:
		return int64(n), true
	}
	return 0, false
}

// nestedMilliCPU reads a NeonVM MilliCPU field: an integer or quantity
// string ("250m", "2").
func nestedMilliCPU(u *unstructured.Unstructured, path ...string) (int64, bool) {
	v, ok, _ := unstructured.NestedFieldNoCopy(u.Object, path...)
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case string:
		q, err := resource.ParseQuantity(n)
		if err != nil {
			return 0, false
		}
		return q.MilliValue(), true
	case int64:
		return n * 1000, true
	case float64:
		return int64(n * 1000), true
	}
	return 0, false
}

func milliOf(c computeplan.CU) int64 { return int64(float64(c)*1000 + 0.5) }

// resizing reports that a running VM has not settled into bounds b: it is
// scaling, its used resources lie outside b, or NeonVM has not yet
// acknowledged the agent's last change (status.currentRevision differs
// from spec.targetRevision).
func resizing(u *unstructured.Unstructured, b computeplan.Bounds) bool {
	if p, _, _ := unstructured.NestedString(u.Object, "status", "phase"); p == "Scaling" {
		return true
	}
	if b != (computeplan.Bounds{}) {
		if use, ok := nestedInt(u, "spec", "guest", "memorySlots", "use"); ok && (use < slots(b.Min) || use > slots(b.Max)) {
			return true
		}
		if use, ok := nestedMilliCPU(u, "spec", "guest", "cpus", "use"); ok && (use < milliOf(b.Min) || use > milliOf(b.Max)) {
			return true
		}
	}
	target, ok := nestedInt(u, "spec", "targetRevision", "revision", "value")
	if !ok {
		return false
	}
	current, ok := nestedInt(u, "status", "currentRevision", "revision", "value")
	return !ok || current != target
}

// resizable checks that VM u can take bounds b live: it autoscales (a
// fixed-size VM runs neither vm-monitor nor an agent loop) and b lies
// within its hotplug range.
func (r *Runtime) resizable(u *unstructured.Unstructured, b computeplan.Bounds) error {
	if u.GetLabels()[LabelAutoscaling] != "true" {
		return fmt.Errorf("neonvm: %s does not autoscale: %w", u.GetName(), core.ErrRestartRequired)
	}
	lo, hi, size, ok := specSlots(u)
	if !ok || size != memorySlotSize {
		return fmt.Errorf("neonvm: %s has no readable memory slots: %w", u.GetName(), core.ErrRestartRequired)
	}
	cpuLo, ok1 := nestedMilliCPU(u, "spec", "guest", "cpus", "min")
	cpuHi, ok2 := nestedMilliCPU(u, "spec", "guest", "cpus", "max")
	if s := slots(b.Min); s < lo || slots(b.Max) > hi || s < 1 || !ok1 || !ok2 ||
		milliOf(b.Min) < cpuLo || milliOf(b.Max) > cpuHi {
		return fmt.Errorf("neonvm: %v–%v is outside the range %s was created with (%v–%v): %w",
			float64(b.Min), float64(b.Max), u.GetName(), float64(bytesToCU(lo*size)), float64(bytesToCU(hi*size)), core.ErrRestartRequired)
	}
	return nil
}

// ResizeCompute implements core.ComputeRuntime. It rewrites the VM's
// bounds annotation, which the autoscaler-agent scales the running VM
// into; InspectCompute reports Resizing until it has. A fixed-size VM, or
// bounds outside the range the VM was created with, need a new VM
// (core.ErrRestartRequired).
func (r *Runtime) ResizeCompute(ctx context.Context, endpointID, computeID string, b computeplan.Bounds) error {
	if b.Min <= 0 || b.Max < b.Min {
		return fmt.Errorf("neonvm: bounds %v–%v: %w", float64(b.Min), float64(b.Max), core.ErrInvalidArgument)
	}
	cur, err := r.findByEndpoint(ctx, endpointID)
	switch {
	case apierrors.IsNotFound(err):
		return fmt.Errorf("neonvm: compute %s: %w", endpointID, core.ErrNotFound)
	case err != nil:
		return fmt.Errorf("neonvm: get %s: %w", endpointID, err)
	}
	name := cur.GetName()
	get := r.get
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			cur, err = get(ctx, name)
		}
		switch {
		case apierrors.IsNotFound(err):
			return fmt.Errorf("neonvm: compute %s: %w", name, core.ErrNotFound)
		case err != nil:
			return fmt.Errorf("neonvm: get %s: %w", name, err)
		case !r.owns(cur) || cur.GetLabels()[LabelComputeID] != computeID || cur.GetDeletionTimestamp() != nil:
			return fmt.Errorf("neonvm: compute %s of %s: %w", computeID, name, core.ErrNotFound)
		}
		if have, ok := vmBounds(cur); ok && have == b {
			r.metrics.resize(ctx, resizeUnchanged)
			return nil
		}
		if err := r.resizable(cur, b); err != nil {
			r.metrics.resize(ctx, resizeRestartRequired)
			return err
		}
		ann, err := boundsAnnotation(b)
		if err != nil {
			return err
		}
		// The resource version makes the patch conditional on the copy
		// checked above, which may come from the cache.
		patch, err := json.Marshal(map[string]any{"metadata": map[string]any{
			"resourceVersion": cur.GetResourceVersion(),
			"annotations":     map[string]string{AnnotationBounds: ann},
		}})
		if err != nil {
			return err
		}
		patched, err := r.client.Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
		switch {
		case apierrors.IsConflict(err) && attempt < 3:
			get = r.getLive
			continue
		case apierrors.IsNotFound(err):
			return fmt.Errorf("neonvm: compute %s: %w", name, core.ErrNotFound)
		case err != nil:
			return fmt.Errorf("neonvm: patch %s bounds: %w", name, err)
		}
		r.wrote(name, pendingWrite{resourceVersion: patched.GetResourceVersion()})
		r.metrics.resize(ctx, resizeApplied)
		r.log.InfoContext(ctx, "neonvm: changed compute bounds", "vm", name, "compute_id", computeID,
			"min_cu", float64(b.Min), "max_cu", float64(b.Max))
		return nil
	}
}

// getLive reads VM name from the API server.
func (r *Runtime) getLive(ctx context.Context, name string) (*unstructured.Unstructured, error) {
	r.metrics.read(ctx, sourceAPI)
	return r.client.Get(ctx, name, metav1.GetOptions{})
}
