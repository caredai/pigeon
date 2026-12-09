package neonvm

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/caredai/pigeon/libs/core"
)

// The Data API runs PostgREST as plain Kubernetes objects next to the
// VMs, one set per branch, all named <prefix><branch_id>: a Secret with
// its PGRST_* variables (the database URI and the key set among them), a
// Deployment of one replica that reads it, and a ClusterIP Service that
// Pigeon's gateway proxies to. PostgREST needs no VM: it holds no data
// and scales with the request rate, not the database.
var (
	DeploymentGVR = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	ServiceGVR    = schema.GroupVersionResource{Group: "", Version: "v1", Resource: "services"}
	SecretGVR     = schema.GroupVersionResource{Group: "", Version: "v1", Resource: "secrets"}
)

// Labels and annotations of Data API objects.
const (
	LabelDataAPIInstance = "pigeon.data-api.instance"
	AnnotationConfigHash = "pigeon.config-hash"
	AnnotationReloadedAt = "pigeon.reloaded-at"
)

// Defaults for the zero fields of DataAPIConfig.
const (
	DefaultDataAPIImage      = "postgrest/postgrest:v16.7"
	DefaultDataAPINamePrefix = "data-api-"
	DataAPIPort              = 3000
	DataAPIAdminPort         = 3001
)

// DataAPIConfig configures a DataAPIRuntime.
type DataAPIConfig struct {
	Image      string
	Namespace  string
	Instance   string
	NamePrefix string
	// NodeSelector and Tolerations place the pods.
	NodeSelector map[string]string
	Tolerations  []map[string]any
	// CPURequest, MemoryRequest and MemoryLimit size the container;
	// defaults 50m, 64Mi and 256Mi.
	CPURequest    string
	MemoryRequest string
	MemoryLimit   string
}

// DataAPIRuntime is the Kubernetes core.DataAPIRuntime.
type DataAPIRuntime struct {
	deployments dynamic.ResourceInterface
	services    dynamic.ResourceInterface
	secrets     dynamic.ResourceInterface
	cfg         DataAPIConfig
	now         func() time.Time
}

var _ core.DataAPIRuntime = (*DataAPIRuntime)(nil)

// NewDataAPI returns a DataAPIRuntime on client.
func NewDataAPI(client dynamic.Interface, cfg DataAPIConfig) (*DataAPIRuntime, error) {
	if client == nil {
		return nil, errors.New("neonvm: no Kubernetes client")
	}
	if cfg.Image == "" {
		cfg.Image = DefaultDataAPIImage
	}
	if cfg.Namespace == "" {
		cfg.Namespace = DefaultNamespace
	}
	if cfg.Instance == "" {
		cfg.Instance = DefaultInstance
	}
	if cfg.NamePrefix == "" {
		cfg.NamePrefix = DefaultDataAPINamePrefix
	}
	if cfg.CPURequest == "" {
		cfg.CPURequest = "50m"
	}
	if cfg.MemoryRequest == "" {
		cfg.MemoryRequest = "64Mi"
	}
	if cfg.MemoryLimit == "" {
		cfg.MemoryLimit = "256Mi"
	}
	return &DataAPIRuntime{
		deployments: client.Resource(DeploymentGVR).Namespace(cfg.Namespace),
		services:    client.Resource(ServiceGVR).Namespace(cfg.Namespace),
		secrets:     client.Resource(SecretGVR).Namespace(cfg.Namespace),
		cfg:         cfg,
		now:         time.Now,
	}, nil
}

func (r *DataAPIRuntime) name(branchID string) string { return r.cfg.NamePrefix + branchID }

// envName is PostgREST's variable for a configuration key.
func envName(key string) string {
	return "PGRST_" + strings.ToUpper(strings.ReplaceAll(key, "-", "_"))
}

func (r *DataAPIRuntime) selector(branchID string) map[string]any {
	return map[string]any{LabelDataAPIInstance: r.cfg.Instance, LabelBranch: branchID}
}

func (r *DataAPIRuntime) labels(l *core.DataAPILaunch) map[string]any {
	return map[string]any{
		LabelDataAPIInstance:     r.cfg.Instance,
		LabelBranch:              l.BranchID,
		LabelProject:             l.ProjectID,
		"app.kubernetes.io/name": "postgrest",
	}
}

func (r *DataAPIRuntime) owns(u *unstructured.Unstructured) bool {
	return u.GetLabels()[LabelDataAPIInstance] == r.cfg.Instance
}

// ApplyDataAPI implements core.DataAPIRuntime. An unchanged configuration
// (the hash annotation) leaves the objects alone; a changed one updates the
// Secret and rolls the Deployment.
func (r *DataAPIRuntime) ApplyDataAPI(ctx context.Context, l core.DataAPILaunch) (core.DataAPIInstance, error) {
	if l.BranchID == "" || l.ProjectID == "" {
		return core.DataAPIInstance{}, fmt.Errorf("neonvm: incomplete data api launch for branch %q: %w", l.BranchID, core.ErrInvalidArgument)
	}
	name, hash := r.name(l.BranchID), l.Hash()
	cur, err := r.deployments.Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		cur = nil
	case err != nil:
		return core.DataAPIInstance{}, fmt.Errorf("neonvm: get deployment %s: %w", name, err)
	case !r.owns(cur):
		return core.DataAPIInstance{}, fmt.Errorf("neonvm: deployment %s is not managed by instance %q", name, r.cfg.Instance)
	case cur.GetAnnotations()[AnnotationConfigHash] == hash:
		if err := r.ensureService(ctx, &l); err != nil {
			return core.DataAPIInstance{}, err
		}
		return r.instance(cur), nil
	}
	if err := r.upsert(ctx, r.secrets, r.secret(&l)); err != nil {
		return core.DataAPIInstance{}, err
	}
	if err := r.ensureService(ctx, &l); err != nil {
		return core.DataAPIInstance{}, err
	}
	d := r.deployment(&l, hash)
	if cur == nil {
		created, err := r.deployments.Create(ctx, d, metav1.CreateOptions{})
		if err != nil {
			return core.DataAPIInstance{}, fmt.Errorf("neonvm: create deployment %s: %w", name, err)
		}
		return r.instance(created), nil
	}
	d.SetResourceVersion(cur.GetResourceVersion())
	updated, err := r.deployments.Update(ctx, d, metav1.UpdateOptions{})
	if err != nil {
		return core.DataAPIInstance{}, fmt.Errorf("neonvm: update deployment %s: %w", name, err)
	}
	return r.instance(updated), nil
}

// upsert creates obj, or replaces the object of the same name.
func (r *DataAPIRuntime) upsert(ctx context.Context, ri dynamic.ResourceInterface, obj *unstructured.Unstructured) error {
	cur, err := ri.Get(ctx, obj.GetName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if _, err := ri.Create(ctx, obj, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("neonvm: create %s %s: %w", obj.GetKind(), obj.GetName(), err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("neonvm: get %s %s: %w", obj.GetKind(), obj.GetName(), err)
	}
	if !r.owns(cur) {
		return fmt.Errorf("neonvm: %s %s is not managed by instance %q", obj.GetKind(), obj.GetName(), r.cfg.Instance)
	}
	obj.SetResourceVersion(cur.GetResourceVersion())
	if _, err := ri.Update(ctx, obj, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("neonvm: update %s %s: %w", obj.GetKind(), obj.GetName(), err)
	}
	return nil
}

func (r *DataAPIRuntime) ensureService(ctx context.Context, l *core.DataAPILaunch) error {
	_, err := r.services.Get(ctx, r.name(l.BranchID), metav1.GetOptions{})
	if err == nil {
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("neonvm: get service %s: %w", r.name(l.BranchID), err)
	}
	if _, err := r.services.Create(ctx, r.service(l), metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("neonvm: create service %s: %w", r.name(l.BranchID), err)
	}
	return nil
}

func (r *DataAPIRuntime) secret(l *core.DataAPILaunch) *unstructured.Unstructured {
	data := map[string]any{}
	for _, m := range []map[string]string{l.Config, l.Secrets} {
		for k, v := range m {
			data[envName(k)] = v
		}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata":   map[string]any{"name": r.name(l.BranchID), "namespace": r.cfg.Namespace, "labels": r.labels(l)},
		"type":       "Opaque",
		"stringData": data,
	}}
}

func (r *DataAPIRuntime) service(l *core.DataAPILaunch) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Service",
		"metadata": map[string]any{"name": r.name(l.BranchID), "namespace": r.cfg.Namespace, "labels": r.labels(l)},
		"spec": map[string]any{
			"type":     "ClusterIP",
			"selector": r.selector(l.BranchID),
			"ports": []any{
				map[string]any{"name": "http", "port": int64(DataAPIPort), "targetPort": "http"},
				map[string]any{"name": "admin", "port": int64(DataAPIAdminPort), "targetPort": "admin"},
			},
		},
	}}
}

func (r *DataAPIRuntime) deployment(l *core.DataAPILaunch, hash string) *unstructured.Unstructured {
	name := r.name(l.BranchID)
	probe := func(path string, period int64) map[string]any {
		return map[string]any{
			"httpGet":       map[string]any{"path": path, "port": "admin"},
			"periodSeconds": period, "failureThreshold": int64(3),
		}
	}
	image := l.Image
	if image == "" {
		image = r.cfg.Image
	}
	pod := map[string]any{
		"automountServiceAccountToken": false,
		"enableServiceLinks":           false,
		"securityContext": map[string]any{
			"runAsNonRoot": true, "runAsUser": int64(1000), "runAsGroup": int64(1000),
			"seccompProfile": map[string]any{"type": "RuntimeDefault"},
		},
		"containers": []any{map[string]any{
			"name":    "postgrest",
			"image":   image,
			"envFrom": []any{map[string]any{"secretRef": map[string]any{"name": name}}},
			"ports": []any{
				map[string]any{"name": "http", "containerPort": int64(DataAPIPort)},
				map[string]any{"name": "admin", "containerPort": int64(DataAPIAdminPort)},
			},
			"readinessProbe": probe("/ready", 5),
			"livenessProbe":  probe("/live", 10),
			"resources": map[string]any{
				"requests": map[string]any{"cpu": r.cfg.CPURequest, "memory": r.cfg.MemoryRequest},
				"limits":   map[string]any{"memory": r.cfg.MemoryLimit},
			},
			"securityContext": map[string]any{
				"allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true,
				"capabilities": map[string]any{"drop": []any{"ALL"}},
			},
		}},
	}
	if len(r.cfg.NodeSelector) > 0 {
		sel := map[string]any{}
		for k, v := range r.cfg.NodeSelector {
			sel[k] = v
		}
		pod["nodeSelector"] = sel
	}
	if len(r.cfg.Tolerations) > 0 {
		ts := make([]any, len(r.cfg.Tolerations))
		for i, t := range r.cfg.Tolerations {
			ts[i] = t
		}
		pod["tolerations"] = ts
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{
			"name": name, "namespace": r.cfg.Namespace, "labels": r.labels(l),
			"annotations": map[string]any{AnnotationConfigHash: hash},
		},
		"spec": map[string]any{
			"replicas":                int64(1),
			"progressDeadlineSeconds": int64(120),
			"selector":                map[string]any{"matchLabels": r.selector(l.BranchID)},
			"strategy": map[string]any{
				"type":          "RollingUpdate",
				"rollingUpdate": map[string]any{"maxUnavailable": int64(0), "maxSurge": int64(1)},
			},
			"template": map[string]any{
				"metadata": map[string]any{
					"labels": r.labels(l),
					// The hash rolls the pods when only the Secret changed.
					"annotations": map[string]any{AnnotationConfigHash: hash},
				},
				"spec": pod,
			},
		},
	}}
}

// instance reads a Deployment's rollout. Addr is the Service while any
// replica is ready, so the gateway keeps serving during a rollout;
// AdminAddr only once the rollout of the current generation is complete,
// so a ready probe on it sees the new configuration.
func (r *DataAPIRuntime) instance(d *unstructured.Unstructured) core.DataAPIInstance {
	labels := d.GetLabels()
	inst := core.DataAPIInstance{
		ProjectID: labels[LabelProject], BranchID: labels[LabelBranch],
		ConfigHash: d.GetAnnotations()[AnnotationConfigHash], Phase: core.ComputePhasePending,
	}
	num := func(path ...string) int64 {
		v, _, _ := unstructured.NestedInt64(d.Object, path...)
		return v
	}
	conds, _, _ := unstructured.NestedSlice(d.Object, "status", "conditions")
	for _, c := range conds {
		m, _ := c.(map[string]any)
		if m["type"] == "Progressing" && m["status"] == "False" {
			inst.Phase = core.ComputePhaseFailed
			inst.Error, _ = m["message"].(string)
			if inst.Error == "" {
				inst.Error, _ = m["reason"].(string)
			}
		}
	}
	host := fmt.Sprintf("%s.%s.svc", d.GetName(), d.GetNamespace())
	if num("status", "readyReplicas") > 0 {
		inst.Addr = net.JoinHostPort(host, strconv.Itoa(DataAPIPort))
	}
	replicas := num("spec", "replicas")
	if inst.Phase != core.ComputePhaseFailed && num("status", "observedGeneration") >= d.GetGeneration() &&
		num("status", "updatedReplicas") >= replicas && num("status", "availableReplicas") >= replicas &&
		num("status", "replicas") == replicas && replicas > 0 {
		inst.Phase = core.ComputePhaseRunning
		inst.AdminAddr = net.JoinHostPort(host, strconv.Itoa(DataAPIAdminPort))
	}
	return inst
}

func (r *DataAPIRuntime) get(ctx context.Context, branchID string) (*unstructured.Unstructured, error) {
	name := r.name(branchID)
	d, err := r.deployments.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) || (err == nil && !r.owns(d)) {
		return nil, fmt.Errorf("neonvm: data api %s: %w", name, core.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("neonvm: get deployment %s: %w", name, err)
	}
	return d, nil
}

// InspectDataAPI implements core.DataAPIRuntime.
func (r *DataAPIRuntime) InspectDataAPI(ctx context.Context, branchID string) (core.DataAPIInstance, error) {
	d, err := r.get(ctx, branchID)
	if err != nil {
		return core.DataAPIInstance{}, err
	}
	return r.instance(d), nil
}

// ReloadDataAPISchema implements core.DataAPIRuntime. Kubernetes cannot
// signal a container, so a reload rolls the Deployment (maxUnavailable 0):
// each new pod loads the schema cache before it takes traffic.
func (r *DataAPIRuntime) ReloadDataAPISchema(ctx context.Context, branchID string) error {
	d, err := r.get(ctx, branchID)
	if err != nil {
		return err
	}
	if err := unstructured.SetNestedField(d.Object, r.now().UTC().Format(time.RFC3339Nano),
		"spec", "template", "metadata", "annotations", AnnotationReloadedAt); err != nil {
		return fmt.Errorf("neonvm: deployment %s: %w", d.GetName(), err)
	}
	if _, err := r.deployments.Update(ctx, d, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("neonvm: update deployment %s: %w", d.GetName(), err)
	}
	return nil
}

// StopDataAPI implements core.DataAPIRuntime: it deletes the Deployment,
// Service and Secret; missing ones are not an error.
func (r *DataAPIRuntime) StopDataAPI(ctx context.Context, branchID string) error {
	name := r.name(branchID)
	bg := metav1.DeletePropagationBackground
	for _, ri := range []dynamic.ResourceInterface{r.deployments, r.services, r.secrets} {
		cur, err := ri.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("neonvm: get %s: %w", name, err)
		}
		if !r.owns(cur) {
			return fmt.Errorf("neonvm: %s %s is not managed by instance %q", cur.GetKind(), name, r.cfg.Instance)
		}
		if err := ri.Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &bg}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("neonvm: delete %s %s: %w", cur.GetKind(), name, err)
		}
	}
	return nil
}

// ListDataAPIs implements core.DataAPIRuntime. A branch whose Secret or
// Service is left without its Deployment (an apply or a stop that did not
// finish, or a Deployment deleted by hand) is listed too, as a pending
// instance without a configuration hash, so the reaper removes what is
// left and an enabled Data API is applied again.
func (r *DataAPIRuntime) ListDataAPIs(ctx context.Context) ([]core.DataAPIInstance, error) {
	opts := metav1.ListOptions{LabelSelector: LabelDataAPIInstance + "=" + r.cfg.Instance}
	list, err := r.deployments.List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("neonvm: list data apis: %w", err)
	}
	out := make([]core.DataAPIInstance, 0, len(list.Items))
	seen := map[string]bool{}
	for i := range list.Items {
		inst := r.instance(&list.Items[i])
		seen[inst.BranchID] = true
		out = append(out, inst)
	}
	for _, ri := range []dynamic.ResourceInterface{r.services, r.secrets} {
		rest, err := ri.List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("neonvm: list data api objects: %w", err)
		}
		for i := range rest.Items {
			labels := rest.Items[i].GetLabels()
			b := labels[LabelBranch]
			if b == "" || seen[b] || rest.Items[i].GetName() != r.name(b) {
				continue
			}
			seen[b] = true
			out = append(out, core.DataAPIInstance{ProjectID: labels[LabelProject], BranchID: b, Phase: core.ComputePhasePending})
		}
	}
	slices.SortFunc(out, func(a, b core.DataAPIInstance) int { return strings.Compare(a.BranchID, b.BranchID) })
	return out, nil
}
