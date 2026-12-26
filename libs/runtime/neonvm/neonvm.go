// Package neonvm implements core.ComputeRuntime on NeonVM, the production
// runtime (architecture §3, §5.1 item 5; roadmap Phase 1b). Each endpoint
// gets one VirtualMachine (vm.neon.tech/v1) whose root disk is a compute
// image built by vm-builder (../neon compute/vm-image-spec-bookworm.yaml);
// the image's entrypoint is compute_ctl, which pulls its spec from Pigeon.
//
// The VirtualMachine carries what neon-autoscaling needs to scale it: the
// autoscaling.neon.tech/enabled label, the bounds and billing-endpoint-id
// annotations, and schedulerName autoscale-scheduler. compute_ctl starts
// vm-monitor only when AUTOSCALING is set in its environment
// (compute_tools/src/compute.rs, start_vm_monitor), so autoscaled computes
// get it; without vm-monitor the autoscaler-agent cannot downscale.
//
// The package talks to the API server through client-go's dynamic client and
// does not import neon-autoscaling's Go types, which pin a Kubernetes
// version of their own.
package neonvm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/metric"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
)

// GVR is the VirtualMachine resource.
var GVR = schema.GroupVersionResource{Group: "vm.neon.tech", Version: "v1", Resource: "virtualmachines"}

// Ports inside the compute VM (architecture §4.4, §5.1). VM-monitor and the
// two metrics ports are scraped by the autoscaler-agent.
const (
	PostgresPort    = 5432
	PoolerPort      = 6432
	HTTPPort        = 3080
	MonitorPort     = 10301
	HostMetricsPort = 9100
	SQLMetricsPort  = 9499
)

// Labels and annotations. neon/* and autoscaling.neon.tech/* are the names
// neon-autoscaling reads (pkg/api/vminfo.go); pigeon.* are Pigeon's own.
const (
	LabelInstance           = "pigeon.instance"
	LabelEndpoint           = "neon/endpoint-id"
	LabelProject            = "neon/project-id"
	LabelBranch             = "pigeon.branch-id"
	LabelComputeID          = "pigeon.compute-id"
	LabelWarmPool           = "pigeon.warm-pool"
	LabelWarmID             = "pigeon.warm-id"
	LabelAutoscaling        = "autoscaling.neon.tech/enabled"
	AnnotationBounds        = "autoscaling.neon.tech/bounds"
	AnnotationBillingEP     = "autoscaling.neon.tech/billing-endpoint-id"
	DefaultSchedulerName    = "autoscale-scheduler"
	DefaultInstance         = "default"
	DefaultNamePrefix       = "compute-"
	DefaultNamespace        = "default"
	DefaultDeletePoll       = 250 * time.Millisecond
	DefaultTerminationGrace = 10 * time.Second
)

// Paths inside the compute image (neon compute/vm-image-spec-bookworm.yaml).
// The emptyDisk is mounted at pgdataMountPath; compute_ctl recreates
// --pgdata with remove_dir_all + create_dir, so --pgdata must be a
// subdirectory inside the mountpoint rather than the mountpoint itself.
const (
	postgresPath    = "/usr/local/bin/postgres"
	pgdataMountPath = "/var/db/postgres/compute"
	pgdataPath      = "/var/db/postgres/compute/pgdata"
)

// memorySlotSize is the size of one NeonVM memory slot. A quarter CU (the
// smallest size) is one slot, so every valid size is a whole number of
// slots.
const memorySlotSize = computeplan.RAMPerCU / 4

// Config configures a Runtime.
type Config struct {
	// Image is the default VM compute image (vm-builder output).
	// ComputeLaunch.Image overrides it.
	Image string
	// Namespace holds the VirtualMachines.
	Namespace string
	// Instance tells apart Pigeon instances sharing a namespace; each
	// manages only VirtualMachines with its label.
	Instance   string
	NamePrefix string
	// SchedulerName schedules autoscaled VMs; empty uses
	// autoscale-scheduler. Fixed-size computes use it too, so the
	// scheduler accounts for them.
	SchedulerName string
	// ExtraNetwork attaches the VM to the Multus overlay
	// (spec.extraNetwork) and reports status.extraNetIP as its address,
	// which survives live migration (architecture §4.4). Otherwise the
	// pod IP is reported.
	ExtraNetwork bool
	// MultusNetwork names the NetworkAttachmentDefinition for
	// ExtraNetwork ("namespace/name"); empty uses the controller's
	// default.
	MultusNetwork string
	// DisableAcceleration runs VMs without KVM (development clusters).
	DisableAcceleration bool
	// RemoteExtBaseURL, if set, is compute_ctl's --remote-ext-base-url:
	// where it downloads the extensions of the spec's remote_extensions.
	RemoteExtBaseURL string
	// CPUScalingMode sets spec.cpuScalingMode: "QmpScaling" (CPU
	// hotplug) or "SysfsScaling" (all CPUs plugged, onlined in the guest
	// by neonvm-daemon). Empty uses the controller's
	// --default-cpu-scaling-mode. QEMU's arm64 virt machine cannot
	// hotplug CPUs, so arm64 clusters need SysfsScaling.
	CPUScalingMode string
	// Env is added to every compute's environment.
	Env map[string]string
	// NodeSelector and Tolerations place the runner pods.
	NodeSelector map[string]string
	Tolerations  []map[string]any
	// TerminationGrace is how long compute_ctl gets to shut down.
	TerminationGrace time.Duration
	// DeletePoll is how often a replaced or stopped VM is checked for
	// deletion.
	DeletePoll time.Duration
	// Limits classify fixed-size computes; zero uses
	// computeplan.DefaultLimits.
	Limits computeplan.Limits
	// CacheSyncTimeout bounds Start's wait for the informer's first
	// list; zero uses DefaultCacheSyncTimeout.
	CacheSyncTimeout time.Duration
	// Log receives the informer's and live resizes' messages; nil uses
	// slog.Default().
	Log *slog.Logger
	// MeterProvider records the runtime's metrics; nil records nothing.
	MeterProvider metric.MeterProvider
	// WarmPoolSize is the target number of pre-booted Empty-state VMs kept
	// ready for instant claim by StartCompute (0 turns the pool off).
	WarmPoolSize int
	// WarmPoolBounds are the hardware CU bounds of warm-pool VMs; defaults
	// to 0.25–2 CU when WarmPoolSize > 0.
	WarmPoolBounds computeplan.Bounds
	// WarmPoolSpecURL and WarmPoolSpecToken let warm-pool VMs pull their
	// Empty config (with JWKS) from Pigeon at boot.
	WarmPoolSpecURL   string
	WarmPoolSpecToken func(computeID string) (string, error)
	// WarmPoolReadyCheck, if set, probes a Running warm VM's compute_ctl
	// HTTP address (e.g. GET /status == "empty") before ReconcileWarmPool
	// promotes it from "warming" to "ready". Nil marks new VMs ready once
	// Running with an IP.
	WarmPoolReadyCheck func(ctx context.Context, warmID, httpAddr string) bool
}

// Runtime is the NeonVM core.ComputeRuntime.
type Runtime struct {
	dyn     dynamic.Interface
	client  dynamic.ResourceInterface
	cfg     Config
	log     *slog.Logger
	metrics *metrics
	// cache is the informer started by Start, nil before.
	cache atomic.Pointer[vmCache]
}

var _ core.ComputeRuntime = (*Runtime)(nil)

// New returns a Runtime on client.
func New(client dynamic.Interface, cfg Config) (*Runtime, error) {
	if client == nil {
		return nil, errors.New("neonvm: no Kubernetes client")
	}
	if cfg.Image == "" {
		return nil, errors.New("neonvm: no compute image")
	}
	if cfg.Namespace == "" {
		cfg.Namespace = DefaultNamespace
	}
	if cfg.Instance == "" {
		cfg.Instance = DefaultInstance
	}
	if cfg.NamePrefix == "" {
		cfg.NamePrefix = DefaultNamePrefix
	}
	if cfg.SchedulerName == "" {
		cfg.SchedulerName = DefaultSchedulerName
	}
	if cfg.TerminationGrace <= 0 {
		cfg.TerminationGrace = DefaultTerminationGrace
	}
	if cfg.DeletePoll <= 0 {
		cfg.DeletePoll = DefaultDeletePoll
	}
	if cfg.Limits == (computeplan.Limits{}) {
		cfg.Limits = computeplan.DefaultLimits
	}
	if cfg.CacheSyncTimeout <= 0 {
		cfg.CacheSyncTimeout = DefaultCacheSyncTimeout
	}
	if cfg.WarmPoolSize > 0 && cfg.WarmPoolBounds == (computeplan.Bounds{}) {
		cfg.WarmPoolBounds = computeplan.Bounds{Min: 0.25, Max: 2}
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	m, err := newMetrics(cfg.MeterProvider)
	if err != nil {
		return nil, fmt.Errorf("neonvm: metrics: %w", err)
	}
	return &Runtime{dyn: client, client: client.Resource(GVR).Namespace(cfg.Namespace), cfg: cfg, log: log, metrics: m}, nil
}

// vmName is the endpoint's VirtualMachine. Endpoint IDs are DNS labels
// ("ep-…"), which Kubernetes accepts in names.
func (r *Runtime) vmName(endpointID string) string { return r.cfg.NamePrefix + endpointID }

// StartCompute implements core.ComputeRuntime.
func (r *Runtime) StartCompute(ctx context.Context, c core.ComputeLaunch) (core.ComputeInstance, error) {
	if c.EndpointID == "" || c.ComputeID == "" || c.SpecURL == "" || c.Bounds.Max <= 0 || c.Bounds.Min <= 0 {
		return core.ComputeInstance{}, fmt.Errorf("neonvm: incomplete launch %+v: %w", c, core.ErrInvalidArgument)
	}
	for range 2 {
		inst, err := r.startCompute(ctx, c)
		if apierrors.IsAlreadyExists(err) {
			// Another caller created the VM between our get and
			// create: replicas waking the same endpoint start the
			// same ComputeID. Once more sees it and returns it.
			continue
		}
		return inst, err
	}
	return r.startCompute(ctx, c)
}

func (r *Runtime) startCompute(ctx context.Context, c core.ComputeLaunch) (core.ComputeInstance, error) {
	name := r.vmName(c.EndpointID)
	cur, err := r.findByEndpoint(ctx, c.EndpointID)
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return core.ComputeInstance{}, fmt.Errorf("neonvm: get %s: %w", name, err)
	case !r.owns(cur):
		return core.ComputeInstance{}, fmt.Errorf("neonvm: virtual machine %s is not managed by instance %q", cur.GetName(), r.cfg.Instance)
	case cur.GetLabels()[LabelComputeID] == c.ComputeID && cur.GetDeletionTimestamp() == nil && isLive(cur):
		// Already started for this ComputeID: a retried Operation.
		return r.instance(cur), nil
	default:
		// An older compute of the endpoint, or this one after it
		// exited: start a new VM once the old one is gone.
		if err := r.deleteAndWait(ctx, cur); err != nil {
			return core.ComputeInstance{}, err
		}
	}
	if r.cfg.WarmPoolSize > 0 && !c.SkipWarmPool {
		if inst, claimed, err := r.claimWarmVM(ctx, c); err != nil {
			r.log.WarnContext(ctx, "neonvm: warm pool claim failed; falling back to cold boot", "endpoint_id", c.EndpointID, "err", err)
		} else if claimed {
			return inst, nil
		}
	}
	vm, err := r.virtualMachine(c, name)
	if err != nil {
		return core.ComputeInstance{}, err
	}
	created, err := r.client.Create(ctx, vm, metav1.CreateOptions{})
	if err != nil {
		if apierrors.IsAlreadyExists(err) {
			// Read it back from the API server: the cache may not
			// have it yet.
			r.wrote(name, pendingWrite{resourceVersion: "0"})
			return core.ComputeInstance{}, err
		}
		if apierrors.IsInvalid(err) || apierrors.IsNotFound(err) {
			// A rejected spec or a missing CRD: retrying will not help.
			return core.ComputeInstance{}, fmt.Errorf("neonvm: create %s: %w: %w", name, err, core.ErrComputeUnavailable)
		}
		return core.ComputeInstance{}, fmt.Errorf("neonvm: create %s: %w", name, err)
	}
	r.wrote(name, pendingWrite{resourceVersion: created.GetResourceVersion()})
	return r.instance(created), nil
}

func (r *Runtime) owns(u *unstructured.Unstructured) bool {
	return u.GetLabels()[LabelInstance] == r.cfg.Instance
}

func isLive(u *unstructured.Unstructured) bool {
	switch phase(u) {
	case core.ComputePhasePending, core.ComputePhaseRunning:
		return true
	}
	return false
}

// autoscaled reports whether b autoscales: fixed-size computes above the
// autoscaling range do not, and neither does a range of one size.
func (r *Runtime) autoscaled(b computeplan.Bounds) bool {
	return b.Min < b.Max && !b.IsFixedSize(r.cfg.Limits)
}

// virtualMachine builds the VirtualMachine for c (architecture §5.1 item
// 5). Computes start at their minimum size (architecture §4.4).
func (r *Runtime) virtualMachine(c core.ComputeLaunch, name string) (*unstructured.Unstructured, error) {
	b := c.Bounds
	minSlots, maxSlots := slots(b.Min), slots(b.Max)
	if minSlots < 1 || maxSlots < minSlots {
		return nil, fmt.Errorf("neonvm: bounds %v–%v are not whole memory slots: %w", b.Min, b.Max, core.ErrInvalidArgument)
	}
	autoscaled := r.autoscaled(b)

	env := []any{}
	for _, k := range slices.Sorted(maps.Keys(r.cfg.Env)) {
		env = append(env, map[string]any{"name": k, "value": r.cfg.Env[k]})
	}
	if autoscaled {
		env = append(env, map[string]any{"name": "AUTOSCALING", "value": "true"})
	}
	if c.SpecToken != "" {
		env = append(env, map[string]any{"name": "NEON_CONTROL_PLANE_TOKEN", "value": c.SpecToken})
	}
	ports := []any{}
	for _, p := range []struct {
		name string
		port int
	}{
		{"postgres", PostgresPort},
		{"pooler", PoolerPort},
		{"http", HTTPPort},
		{"monitor", MonitorPort},
		{"host-metrics", HostMetricsPort},
		{"sql-metrics", SQLMetricsPort},
	} {
		ports = append(ports, map[string]any{"name": p.name, "port": int64(p.port)})
	}

	labels := map[string]any{
		LabelInstance:  r.cfg.Instance,
		LabelEndpoint:  c.EndpointID,
		LabelProject:   c.ProjectID,
		LabelBranch:    c.BranchID,
		LabelComputeID: c.ComputeID,
	}
	annotations := map[string]any{AnnotationBillingEP: c.EndpointID}
	if autoscaled {
		labels[LabelAutoscaling] = "true"
		bounds, err := boundsAnnotation(b)
		if err != nil {
			return nil, err
		}
		annotations[AnnotationBounds] = bounds
	}

	image := c.Image
	if image == "" {
		image = r.cfg.Image
	}
	spec := map[string]any{
		"schedulerName":                 r.cfg.SchedulerName,
		"restartPolicy":                 "Never",
		"terminationGracePeriodSeconds": int64(r.cfg.TerminationGrace / time.Second),
		"enableAcceleration":            !r.cfg.DisableAcceleration,
		"guest": map[string]any{
			"cpus": map[string]any{
				"min": milliCPU(b.Min), "max": milliCPU(b.Max), "use": milliCPU(b.Min),
			},
			"memorySlotSize": strconv.FormatInt(memorySlotSize, 10),
			"memorySlots":    map[string]any{"min": minSlots, "max": maxSlots, "use": minSlots},
			"rootDisk": map[string]any{
				"image":           image,
				"imagePullPolicy": "IfNotPresent",
			},
			"args":  r.computeCtlArgs(c),
			"env":   env,
			"ports": ports,
		},
		// Postgres data, the LFC and temporary files live on a local
		// disk sized from the maximum CU (architecture §4.2), with a
		// quota compute_ctl sets (--set-disk-quota-for-fs).
		"disks": []any{map[string]any{
			"name":      "pgdata",
			"mountPath": pgdataMountPath,
			"emptyDisk": map[string]any{
				"size":         strconv.FormatInt(computeplan.TempDiskBytes(b), 10),
				"enableQuotas": true,
			},
		}},
	}
	if r.cfg.CPUScalingMode != "" {
		spec["cpuScalingMode"] = r.cfg.CPUScalingMode
	}
	if r.cfg.ExtraNetwork {
		en := map[string]any{"enable": true, "interface": "net1"}
		if r.cfg.MultusNetwork != "" {
			en["multusNetwork"] = r.cfg.MultusNetwork
		}
		spec["extraNetwork"] = en
	}
	if len(r.cfg.NodeSelector) > 0 {
		ns := map[string]any{}
		for k, v := range r.cfg.NodeSelector {
			ns[k] = v
		}
		spec["nodeSelector"] = ns
	}
	if len(r.cfg.Tolerations) > 0 {
		ts := make([]any, len(r.cfg.Tolerations))
		for i, t := range r.cfg.Tolerations {
			ts[i] = t
		}
		spec["tolerations"] = ts
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": GVR.GroupVersion().String(),
		"kind":       "VirtualMachine",
		"metadata": map[string]any{
			"name":        name,
			"namespace":   r.cfg.Namespace,
			"labels":      labels,
			"annotations": annotations,
		},
		"spec": spec,
	}}, nil
}

// slots is the number of memory slots of size c.
func slots(c computeplan.CU) int64 {
	b := c.RAMBytes()
	if b%memorySlotSize != 0 {
		return 0
	}
	return b / memorySlotSize
}

// milliCPU formats c as NeonVM's MilliCPU: whole CPUs as integers, others
// in millicores.
func milliCPU(c computeplan.CU) string {
	m := int64(float64(c)*1000 + 0.5)
	if m%1000 == 0 {
		return strconv.FormatInt(m/1000, 10)
	}
	return strconv.FormatInt(m, 10) + "m"
}

// deleteAndWait deletes u and waits until it is gone, so a VM of the same
// name can be created.
func (r *Runtime) deleteAndWait(ctx context.Context, u *unstructured.Unstructured) error {
	name := u.GetName()
	if u.GetDeletionTimestamp() == nil {
		uid := u.GetUID()
		policy := metav1.DeletePropagationBackground
		err := r.client.Delete(ctx, name, metav1.DeleteOptions{
			Preconditions:     &metav1.Preconditions{UID: &uid},
			PropagationPolicy: &policy,
		})
		if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
			return fmt.Errorf("neonvm: delete %s: %w", name, err)
		}
		r.wrote(name, pendingWrite{deleting: true})
	}
	tick := time.NewTicker(r.cfg.DeletePoll)
	defer tick.Stop()
	for {
		cur, err := r.get(ctx, name)
		if apierrors.IsNotFound(err) || (err == nil && cur.GetUID() != u.GetUID()) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("neonvm: get %s: %w", name, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("neonvm: waiting for %s to be deleted: %w", name, ctx.Err())
		case <-tick.C:
		}
	}
}

// StopCompute implements core.ComputeRuntime. It returns once the VM is
// gone.
func (r *Runtime) StopCompute(ctx context.Context, endpointID string) error {
	cur, err := r.findByEndpoint(ctx, endpointID)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("neonvm: get %s: %w", endpointID, err)
	}
	if !r.owns(cur) {
		return fmt.Errorf("neonvm: virtual machine %s is not managed by instance %q", cur.GetName(), r.cfg.Instance)
	}
	return r.deleteAndWait(ctx, cur)
}

// InspectCompute implements core.ComputeRuntime.
func (r *Runtime) InspectCompute(ctx context.Context, endpointID string) (core.ComputeInstance, error) {
	cur, err := r.findByEndpoint(ctx, endpointID)
	if apierrors.IsNotFound(err) || (err == nil && !r.owns(cur)) {
		return core.ComputeInstance{}, fmt.Errorf("neonvm: compute %s: %w", endpointID, core.ErrNotFound)
	}
	if err != nil {
		return core.ComputeInstance{}, fmt.Errorf("neonvm: get %s: %w", endpointID, err)
	}
	return r.instance(cur), nil
}

// ListComputes implements core.ComputeRuntime. Unclaimed warm-pool VMs are
// excluded so reapers never terminate idle pool capacity.
func (r *Runtime) ListComputes(ctx context.Context) ([]core.ComputeInstance, error) {
	vms, err := r.list(ctx)
	if err != nil {
		return nil, fmt.Errorf("neonvm: list computes: %w", err)
	}
	out := make([]core.ComputeInstance, 0, len(vms))
	for _, u := range vms {
		if u.GetLabels()[LabelWarmPool] != "" {
			continue
		}
		out = append(out, r.instance(u))
	}
	slices.SortFunc(out, func(a, b core.ComputeInstance) int { return strings.Compare(a.EndpointID, b.EndpointID) })
	return out, nil
}

// instance converts a VirtualMachine to the runtime-neutral view.
func (r *Runtime) instance(u *unstructured.Unstructured) core.ComputeInstance {
	labels := u.GetLabels()
	inst := core.ComputeInstance{
		EndpointID:    labels[LabelEndpoint],
		ProjectID:     labels[LabelProject],
		BranchID:      labels[LabelBranch],
		ComputeID:     labels[LabelComputeID],
		AuthComputeID: labels[LabelWarmID],
		Phase:         phase(u),
	}
	inst.Image, _, _ = unstructured.NestedString(u.Object, "spec", "guest", "rootDisk", "image")
	if t := u.GetCreationTimestamp(); !t.IsZero() {
		inst.StartedAt = t.UTC()
	}
	if u.GetDeletionTimestamp() != nil && inst.Phase != core.ComputePhaseFailed {
		// Being deleted: no longer a compute to route to.
		inst.Phase = core.ComputePhaseSucceeded
	}
	if inst.Phase == core.ComputePhaseFailed {
		inst.Error = failure(u)
	}
	inst.Bounds, _ = vmBounds(u)
	if inst.Phase == core.ComputePhaseRunning {
		inst.Resizing = resizing(u, inst.Bounds)
	}
	if inst.Phase == core.ComputePhaseRunning {
		if ip := r.address(u); ip != "" {
			inst.PostgresAddr = net.JoinHostPort(ip, strconv.Itoa(PostgresPort))
			inst.PoolerAddr = net.JoinHostPort(ip, strconv.Itoa(PoolerPort))
			inst.HTTPAddr = net.JoinHostPort(ip, strconv.Itoa(HTTPPort))
			if alt := r.secondaryAddress(u); alt != "" && alt != ip {
				inst.SecondaryIP = alt
			}
		}
	}
	return inst
}

// secondaryAddress returns the alternate VM IP (podIP when ExtraNetwork is
// enabled, or extraNetIP otherwise) so source-IP-authenticated collectors
// like the syslog receiver admit traffic originating from either interface.
func (r *Runtime) secondaryAddress(u *unstructured.Unstructured) string {
	field := "extraNetIP"
	if r.cfg.ExtraNetwork {
		field = "podIP"
	}
	ip, _, _ := unstructured.NestedString(u.Object, "status", field)
	return ip
}

// phase maps NeonVM's VmPhase (neonvm/apis/neonvm/v1/virtualmachine_types.go):
// the VM runs while it scales and migrates too.
func phase(u *unstructured.Unstructured) core.ComputePhase {
	p, _, _ := unstructured.NestedString(u.Object, "status", "phase")
	switch p {
	case "Running", "Scaling", "PreMigrating", "Migrating":
		return core.ComputePhaseRunning
	case "Succeeded":
		return core.ComputePhaseSucceeded
	case "Failed":
		return core.ComputePhaseFailed
	}
	return core.ComputePhasePending
}

// failure describes a failed VM from its conditions.
func failure(u *unstructured.Unstructured) string {
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for i := len(conds) - 1; i >= 0; i-- {
		m, _ := conds[i].(map[string]any)
		if msg, _ := m["message"].(string); msg != "" {
			return msg
		}
	}
	return "virtual machine failed"
}

// address is the VM's IP: extraNetIP with the overlay network, which
// survives live migration, otherwise the runner pod's IP.
func (r *Runtime) address(u *unstructured.Unstructured) string {
	field := "podIP"
	if r.cfg.ExtraNetwork {
		field = "extraNetIP"
	}
	ip, _, _ := unstructured.NestedString(u.Object, "status", field)
	return ip
}

// computeCtlArgs are compute_ctl's arguments in the VM.
func (r *Runtime) computeCtlArgs(c core.ComputeLaunch) []any {
	args := []any{
		"--pgdata", pgdataPath,
		"--connstr", fmt.Sprintf("postgresql://cloud_admin@127.0.0.1:%d/postgres", PostgresPort),
		"--pgbin", postgresPath,
		"--compute-id", c.ComputeID,
		"--control-plane-uri", c.SpecURL,
		"--set-disk-quota-for-fs", pgdataMountPath,
		"--filecache-connstr", fmt.Sprintf("host=127.0.0.1 port=%d dbname=postgres user=cloud_admin sslmode=disable application_name=vm-monitor", PostgresPort),
	}
	if r.cfg.RemoteExtBaseURL != "" {
		args = append(args, "--remote-ext-base-url", r.cfg.RemoteExtBaseURL)
	}
	return args
}
