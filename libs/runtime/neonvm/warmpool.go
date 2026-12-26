package neonvm

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"net"
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/caredai/pigeon/libs/core"
)

const (
	warmPoolReadyValue   = "ready"
	warmPoolWarmingValue = "warming"
)

// findByEndpoint locates the VirtualMachine currently serving endpointID.
// Cold-booted computes live at vmName(endpointID) (O(1) lookup); claimed
// warm-pool VMs retain their pool name and are matched by LabelEndpoint.
func (r *Runtime) findByEndpoint(ctx context.Context, endpointID string) (*unstructured.Unstructured, error) {
	name := r.vmName(endpointID)
	u, err := r.get(ctx, name)
	if err == nil || !apierrors.IsNotFound(err) {
		return u, err
	}
	// Only scan by label for claimed warm-pool VMs when warm pooling is
	// enabled or the in-memory informer cache is already synced.
	if r.cfg.WarmPoolSize <= 0 && r.cache.Load() == nil {
		return nil, err
	}
	vms, lerr := r.list(ctx)
	if lerr != nil {
		return nil, lerr
	}
	var fallback *unstructured.Unstructured
	for _, vm := range vms {
		if vm.GetLabels()[LabelEndpoint] != endpointID || vm.GetLabels()[LabelWarmPool] != "" {
			continue
		}
		if vm.GetDeletionTimestamp() == nil && isLive(vm) {
			return vm, nil
		}
		fallback = vm
	}
	if fallback != nil {
		return fallback, nil
	}
	return nil, err
}

// newWarmID generates a unique warm-pool compute ID ("warm-<12 hex>").
func newWarmID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return core.WarmComputePrefix + hex.EncodeToString(b[:])
}

// claimWarmVM attempts to claim an idle, Running warm-pool VM compatible with c.
// Optimistic concurrency (metadata.resourceVersion on Update) ensures that at
// most one caller can claim any warm VM even across multiple api replicas.
func (r *Runtime) claimWarmVM(ctx context.Context, c core.ComputeLaunch) (core.ComputeInstance, bool, error) {
	wantImg := c.Image
	if wantImg == "" {
		wantImg = r.cfg.Image
	}
	vms, err := r.list(ctx)
	if err != nil {
		return core.ComputeInstance{}, false, err
	}
	for _, vm := range vms {
		if vm.GetLabels()[LabelWarmPool] != warmPoolReadyValue || vm.GetDeletionTimestamp() != nil {
			continue
		}
		if phase(vm) != core.ComputePhaseRunning || r.address(vm) == "" {
			continue
		}
		img, _, _ := unstructured.NestedString(vm.Object, "spec", "guest", "rootDisk", "image")
		if img != wantImg {
			continue
		}
		// Bounds must fit inside the warm VM's immutable hotplug range.
		if err := r.resizable(vm, c.Bounds); err != nil {
			continue
		}
		// Claim atomically via Update with the candidate's resourceVersion.
		cp := vm.DeepCopy()
		labels := maps.Clone(cp.GetLabels())
		if labels == nil {
			labels = map[string]string{}
		}
		delete(labels, LabelWarmPool)
		labels[LabelEndpoint] = c.EndpointID
		labels[LabelProject] = c.ProjectID
		labels[LabelBranch] = c.BranchID
		labels[LabelComputeID] = c.ComputeID
		if !r.autoscaled(c.Bounds) {
			delete(labels, LabelAutoscaling)
		}
		cp.SetLabels(labels)

		anns := maps.Clone(cp.GetAnnotations())
		if anns == nil {
			anns = map[string]string{}
		}
		anns[AnnotationBillingEP] = c.EndpointID
		if r.autoscaled(c.Bounds) {
			bStr, err := boundsAnnotation(c.Bounds)
			if err != nil {
				return core.ComputeInstance{}, false, err
			}
			anns[AnnotationBounds] = bStr
		} else {
			delete(anns, AnnotationBounds)
		}
		cp.SetAnnotations(anns)

		updated, err := r.client.Update(ctx, cp, metav1.UpdateOptions{})
		if err != nil {
			if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
				// Another replica claimed or deleted this warm VM; try the next one.
				continue
			}
			return core.ComputeInstance{}, false, fmt.Errorf("neonvm: claim warm %s: %w", vm.GetName(), err)
		}
		r.wrote(updated.GetName(), pendingWrite{resourceVersion: updated.GetResourceVersion()})
		inst := r.instance(updated)
		inst.WarmClaimed = true
		return inst, true, nil
	}
	return core.ComputeInstance{}, false, nil
}

// ReconcileWarmPool maintains WarmPoolSize pre-booted Empty-state VMs for
// sub-second cold starts: deletes failed, mismatched-image, or excess warm VMs
// and boots replacements up to WarmPoolSize.
func (r *Runtime) ReconcileWarmPool(ctx context.Context) error {
	if r.cfg.WarmPoolSize <= 0 || r.cfg.WarmPoolSpecURL == "" {
		return nil
	}
	vms, err := r.list(ctx)
	if err != nil {
		return fmt.Errorf("neonvm: warm pool list: %w", err)
	}
	var healthy []*unstructured.Unstructured
	for _, vm := range vms {
		state := vm.GetLabels()[LabelWarmPool]
		if (state != warmPoolReadyValue && state != warmPoolWarmingValue) || vm.GetDeletionTimestamp() != nil {
			continue
		}
		img, _, _ := unstructured.NestedString(vm.Object, "spec", "guest", "rootDisk", "image")
		if !isLive(vm) || img != r.cfg.Image || r.resizable(vm, r.cfg.WarmPoolBounds) != nil {
			_ = r.deleteWarm(ctx, vm)
			continue
		}
		if state == warmPoolWarmingValue && phase(vm) == core.ComputePhaseRunning {
			if ip := r.address(vm); ip != "" {
				httpAddr := net.JoinHostPort(ip, strconv.Itoa(HTTPPort))
				if r.cfg.WarmPoolReadyCheck == nil || r.cfg.WarmPoolReadyCheck(ctx, vm.GetLabels()[LabelWarmID], httpAddr) {
					cp := vm.DeepCopy()
					labels := maps.Clone(cp.GetLabels())
					labels[LabelWarmPool] = warmPoolReadyValue
					cp.SetLabels(labels)
					if updated, err := r.client.Update(ctx, cp, metav1.UpdateOptions{}); err == nil {
						r.wrote(updated.GetName(), pendingWrite{resourceVersion: updated.GetResourceVersion()})
						vm = updated
					}
				}
			}
		}
		healthy = append(healthy, vm)
	}
	// Trim excess warm VMs if pool size was reduced.
	for len(healthy) > r.cfg.WarmPoolSize {
		excess := healthy[len(healthy)-1]
		healthy = healthy[:len(healthy)-1]
		_ = r.deleteWarm(ctx, excess)
	}
	// Top up to WarmPoolSize.
	initialState := warmPoolReadyValue
	if r.cfg.WarmPoolReadyCheck != nil {
		initialState = warmPoolWarmingValue
	}
	for len(healthy) < r.cfg.WarmPoolSize {
		warmID := newWarmID()
		var specTok string
		if r.cfg.WarmPoolSpecToken != nil {
			specTok, err = r.cfg.WarmPoolSpecToken(warmID)
			if err != nil {
				return fmt.Errorf("neonvm: warm spec token: %w", err)
			}
		}
		vm, err := r.virtualMachine(core.ComputeLaunch{
			EndpointID: warmID,
			ComputeID:  warmID,
			Bounds:     r.cfg.WarmPoolBounds,
			SpecURL:    r.cfg.WarmPoolSpecURL,
			SpecToken:  specTok,
			Image:      r.cfg.Image,
		}, r.cfg.NamePrefix+warmID)
		if err != nil {
			return err
		}
		labels := vm.GetLabels()
		delete(labels, LabelEndpoint)
		delete(labels, LabelProject)
		delete(labels, LabelBranch)
		delete(labels, LabelComputeID)
		labels[LabelWarmPool] = initialState
		labels[LabelWarmID] = warmID
		labels[LabelAutoscaling] = "true"
		vm.SetLabels(labels)
		anns := vm.GetAnnotations()
		delete(anns, AnnotationBillingEP)
		vm.SetAnnotations(anns)

		created, err := r.client.Create(ctx, vm, metav1.CreateOptions{})
		if err != nil {
			return fmt.Errorf("neonvm: create warm VM %s: %w", warmID, err)
		}
		r.wrote(created.GetName(), pendingWrite{resourceVersion: created.GetResourceVersion()})
		healthy = append(healthy, created)
	}
	return nil
}

func (r *Runtime) deleteWarm(ctx context.Context, u *unstructured.Unstructured) error {
	uid := u.GetUID()
	policy := metav1.DeletePropagationBackground
	err := r.client.Delete(ctx, u.GetName(), metav1.DeleteOptions{
		Preconditions:     &metav1.Preconditions{UID: &uid},
		PropagationPolicy: &policy,
	})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	r.wrote(u.GetName(), pendingWrite{deleting: true})
	return nil
}
