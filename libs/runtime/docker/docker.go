// Package docker implements core.ComputeRuntime on a Docker Engine for local
// development and CI (architecture §3, roadmap Phase 1). Each endpoint gets
// one container of the Neon compute image (../neon
// compute/compute-node.Dockerfile, entrypoint compute_ctl), started with
// --control-plane-uri so compute_ctl pulls its spec from Pigeon. There is no
// autoscaling: a compute runs at its maximum CU when limits are enforced.
package docker

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
)

// API is the part of the Docker Engine client the runtime uses;
// *client.Client implements it, and tests substitute a fake.
type API interface {
	ContainerCreate(ctx context.Context, options client.ContainerCreateOptions) (client.ContainerCreateResult, error)
	ContainerStart(ctx context.Context, containerID string, options client.ContainerStartOptions) (client.ContainerStartResult, error)
	ContainerInspect(ctx context.Context, containerID string, options client.ContainerInspectOptions) (client.ContainerInspectResult, error)
	ContainerStop(ctx context.Context, containerID string, options client.ContainerStopOptions) (client.ContainerStopResult, error)
	ContainerRemove(ctx context.Context, containerID string, options client.ContainerRemoveOptions) (client.ContainerRemoveResult, error)
	ContainerList(ctx context.Context, options client.ContainerListOptions) (client.ContainerListResult, error)
	ContainerKill(ctx context.Context, containerID string, options client.ContainerKillOptions) (client.ContainerKillResult, error)
	ImageInspect(ctx context.Context, imageID string, inspectOpts ...client.ImageInspectOption) (client.ImageInspectResult, error)
	ImagePull(ctx context.Context, refStr string, options client.ImagePullOptions) (client.ImagePullResponse, error)
}

// Ports inside the compute container (architecture §4.4, §5.1).
const (
	PostgresPort = 5432
	PoolerPort   = 6432
	HTTPPort     = 3080
)

// Labels on compute containers. The neon/* names match the NeonVM labels.
const (
	LabelInstance  = "pigeon.instance"
	LabelEndpoint  = "neon/endpoint-id"
	LabelProject   = "neon/project-id"
	LabelBranch    = "pigeon.branch-id"
	LabelComputeID = "pigeon.compute-id"
)

// Paths inside the compute image.
const (
	computeCtlPath = "/usr/local/bin/compute_ctl"
	postgresPath   = "/usr/local/bin/postgres"
	pgdataPath     = "/var/db/postgres/compute"
)

// Defaults for the zero fields of Config.
const (
	DefaultInstance    = "default"
	DefaultNamePrefix  = "pigeon-compute-"
	DefaultStopTimeout = 10 * time.Second
	DefaultHostIP      = "127.0.0.1"
)

// Config configures a Runtime.
type Config struct {
	// Image is the default compute image, e.g. a local build of
	// compute-node-v19. ComputeLaunch.Image overrides it.
	Image string
	// Network is the Docker network computes join; it must reach the
	// pageserver, safekeepers and Pigeon's spec URL. Empty uses Docker's
	// default bridge.
	Network string
	// PublishPorts publishes Postgres and compute_ctl's HTTP port on
	// HostIP with ephemeral host ports, and reports those as the compute's
	// addresses: for Pigeon and the proxy running on the host. Otherwise
	// the addresses are the container's IP on Network.
	PublishPorts bool
	HostIP       string
	// Instance tells apart Pigeon instances sharing one Docker daemon;
	// each manages only containers with its label.
	Instance   string
	NamePrefix string
	// StopTimeout is how long compute_ctl gets to shut down before SIGKILL.
	StopTimeout time.Duration
	// EnforceLimits caps CPU and memory at the endpoint's maximum CU
	// (1 vCPU and 4 GiB per CU).
	EnforceLimits bool
	// PullImages pulls a missing image. Off by default: compute images
	// are large, and a missing one fails StartCompute with
	// core.ErrComputeUnavailable instead.
	PullImages bool
	// Env is added to every compute's environment.
	Env []string
	// RemoteExtBaseURL, if set, is compute_ctl's --remote-ext-base-url:
	// where it downloads the extensions of the spec's remote_extensions.
	RemoteExtBaseURL string
}

// Runtime is the Docker core.ComputeRuntime.
type Runtime struct {
	api API
	cfg Config
}

var _ core.ComputeRuntime = (*Runtime)(nil)

// New returns a Runtime on api.
func New(api API, cfg Config) (*Runtime, error) {
	if api == nil {
		return nil, errors.New("docker: no Docker client")
	}
	if cfg.Image == "" {
		return nil, errors.New("docker: no compute image")
	}
	if cfg.Instance == "" {
		cfg.Instance = DefaultInstance
	}
	if cfg.NamePrefix == "" {
		cfg.NamePrefix = DefaultNamePrefix
	}
	if cfg.StopTimeout <= 0 {
		cfg.StopTimeout = DefaultStopTimeout
	}
	if cfg.HostIP == "" {
		cfg.HostIP = DefaultHostIP
	}
	if _, err := netip.ParseAddr(cfg.HostIP); err != nil {
		return nil, fmt.Errorf("docker: host IP: %w", err)
	}
	return &Runtime{api: api, cfg: cfg}, nil
}

// NewFromEnv returns a Runtime on a Docker client configured from the
// environment (DOCKER_HOST and friends), and the client so the caller can
// close it.
func NewFromEnv(cfg Config) (*Runtime, *client.Client, error) {
	c, err := client.New(client.FromEnv)
	if err != nil {
		return nil, nil, fmt.Errorf("docker: %w", err)
	}
	r, err := New(c, cfg)
	if err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	return r, c, nil
}

// containerName is the endpoint's container. Endpoint IDs are DNS labels
// ("ep-…"), which Docker accepts in names.
func (r *Runtime) containerName(endpointID string) string {
	return r.cfg.NamePrefix + endpointID
}

func isNotFound(err error) bool { return errdefs.IsNotFound(err) }

// StartCompute implements core.ComputeRuntime.
func (r *Runtime) StartCompute(ctx context.Context, c core.ComputeLaunch) (core.ComputeInstance, error) {
	if c.EndpointID == "" || c.ComputeID == "" || c.SpecURL == "" {
		return core.ComputeInstance{}, fmt.Errorf("docker: incomplete launch %+v: %w", c, core.ErrInvalidArgument)
	}
	inst, err := r.startCompute(ctx, c)
	if errdefs.IsConflict(err) {
		// Another caller created the container between our inspect and
		// create: replicas waking the same endpoint start the same
		// ComputeID. Once more sees its container and returns it.
		inst, err = r.startCompute(ctx, c)
	}
	return inst, err
}

func (r *Runtime) startCompute(ctx context.Context, c core.ComputeLaunch) (core.ComputeInstance, error) {
	name := r.containerName(c.EndpointID)
	cur, err := r.api.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	switch {
	case isNotFound(err):
	case err != nil:
		return core.ComputeInstance{}, fmt.Errorf("docker: inspect %s: %w", name, err)
	case !r.owns(cur.Container):
		return core.ComputeInstance{}, fmt.Errorf("docker: container %s is not managed by instance %q", name, r.cfg.Instance)
	case cur.Container.Config.Labels[LabelComputeID] == c.ComputeID && isLive(cur.Container.State):
		// Already started for this ComputeID: a retried Operation.
		if cur.Container.State.Status == container.StateCreated {
			if _, err := r.api.ContainerStart(ctx, cur.Container.ID, client.ContainerStartOptions{}); err != nil {
				return core.ComputeInstance{}, fmt.Errorf("docker: start %s: %w", name, err)
			}
		}
		return r.inspect(ctx, cur.Container.ID)
	default:
		// An older compute of the endpoint, or this one after it exited:
		// start from a clean container, as a new VM would.
		if err := r.remove(ctx, cur.Container.ID); err != nil {
			return core.ComputeInstance{}, err
		}
	}

	image := cmp(c.Image, r.cfg.Image)
	if err := r.ensureImage(ctx, image); err != nil {
		return core.ComputeInstance{}, err
	}
	created, err := r.api.ContainerCreate(ctx, r.createOptions(c, name, image))
	if err != nil {
		return core.ComputeInstance{}, fmt.Errorf("docker: create %s: %w", name, err)
	}
	if _, err := r.api.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		// Leave nothing half-made behind; the retry creates it again.
		_ = r.remove(context.WithoutCancel(ctx), created.ID)
		return core.ComputeInstance{}, fmt.Errorf("docker: start %s: %w", name, err)
	}
	return r.inspect(ctx, created.ID)
}

func cmp(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (r *Runtime) owns(c container.InspectResponse) bool {
	return c.Config != nil && c.Config.Labels[LabelInstance] == r.cfg.Instance
}

func isLive(s *container.State) bool {
	if s == nil {
		return false
	}
	switch s.Status {
	case container.StateCreated, container.StateRunning, container.StateRestarting:
		return true
	}
	return false
}

func (r *Runtime) ensureImage(ctx context.Context, image string) error {
	_, err := r.api.ImageInspect(ctx, image)
	if err == nil {
		return nil
	}
	if !isNotFound(err) {
		return fmt.Errorf("docker: inspect image %s: %w", image, err)
	}
	if !r.cfg.PullImages {
		return fmt.Errorf("docker: image %s is not present; build or pull it: %w", image, core.ErrComputeUnavailable)
	}
	resp, err := r.api.ImagePull(ctx, image, client.ImagePullOptions{})
	if err != nil {
		return fmt.Errorf("docker: pull %s: %w", image, err)
	}
	defer func() { _ = resp.Close() }()
	if err := resp.Wait(ctx); err != nil {
		return fmt.Errorf("docker: pull %s: %w", image, err)
	}
	return nil
}

func (r *Runtime) createOptions(c core.ComputeLaunch, name, image string) client.ContainerCreateOptions {
	env := slices.Clone(r.cfg.Env)
	if c.SpecToken != "" {
		env = append(env, "NEON_CONTROL_PLANE_TOKEN="+c.SpecToken)
	}
	cfg := &container.Config{
		Image:      image,
		Entrypoint: []string{computeCtlPath},
		Cmd: []string{
			"--pgdata", pgdataPath,
			"--connstr", fmt.Sprintf("postgresql://cloud_admin@localhost:%d/postgres", PostgresPort),
			"--pgbin", postgresPath,
			"--compute-id", c.ComputeID,
			"--control-plane-uri", c.SpecURL,
		},
		Env: env,
		Labels: map[string]string{
			LabelInstance:  r.cfg.Instance,
			LabelEndpoint:  c.EndpointID,
			LabelProject:   c.ProjectID,
			LabelBranch:    c.BranchID,
			LabelComputeID: c.ComputeID,
		},
		ExposedPorts: network.PortSet{},
	}
	if r.cfg.RemoteExtBaseURL != "" {
		cfg.Cmd = append(cfg.Cmd, "--remote-ext-base-url", r.cfg.RemoteExtBaseURL)
	}
	host := &container.HostConfig{}
	if r.cfg.Network != "" {
		host.NetworkMode = container.NetworkMode(r.cfg.Network)
	}
	for _, p := range []int{PostgresPort, HTTPPort} {
		cfg.ExposedPorts[tcpPort(p)] = struct{}{}
	}
	if r.cfg.PublishPorts {
		hostIP := netip.MustParseAddr(r.cfg.HostIP)
		host.PortBindings = network.PortMap{}
		for _, p := range []int{PostgresPort, HTTPPort} {
			// An empty HostPort asks Docker for an ephemeral port.
			host.PortBindings[tcpPort(p)] = []network.PortBinding{{HostIP: hostIP}}
		}
	}
	if r.cfg.EnforceLimits && c.Bounds.Max > 0 {
		host.NanoCPUs = int64(float64(c.Bounds.Max) * 1e9)
		host.Memory = c.Bounds.Max.RAMBytes()
	}
	return client.ContainerCreateOptions{Name: name, Config: cfg, HostConfig: host}
}

func tcpPort(p int) network.Port {
	return network.MustParsePort(strconv.Itoa(p) + "/tcp")
}

// remove stops a container gracefully, then deletes it with its anonymous
// volumes. A missing container is not an error.
func (r *Runtime) remove(ctx context.Context, id string) error {
	timeout := int(r.cfg.StopTimeout / time.Second)
	if _, err := r.api.ContainerStop(ctx, id, client.ContainerStopOptions{Timeout: &timeout}); err != nil && !isNotFound(err) {
		return fmt.Errorf("docker: stop %s: %w", id, err)
	}
	if _, err := r.api.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !isNotFound(err) {
		return fmt.Errorf("docker: remove %s: %w", id, err)
	}
	return nil
}

// StopCompute implements core.ComputeRuntime.
func (r *Runtime) StopCompute(ctx context.Context, endpointID string) error {
	name := r.containerName(endpointID)
	cur, err := r.api.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("docker: inspect %s: %w", name, err)
	}
	if !r.owns(cur.Container) {
		return fmt.Errorf("docker: container %s is not managed by instance %q", name, r.cfg.Instance)
	}
	return r.remove(ctx, cur.Container.ID)
}

// InspectCompute implements core.ComputeRuntime.
func (r *Runtime) InspectCompute(ctx context.Context, endpointID string) (core.ComputeInstance, error) {
	return r.inspect(ctx, r.containerName(endpointID))
}

func (r *Runtime) inspect(ctx context.Context, idOrName string) (core.ComputeInstance, error) {
	res, err := r.api.ContainerInspect(ctx, idOrName, client.ContainerInspectOptions{})
	if isNotFound(err) || (err == nil && !r.owns(res.Container)) {
		return core.ComputeInstance{}, fmt.Errorf("docker: compute %s: %w", idOrName, core.ErrNotFound)
	}
	if err != nil {
		return core.ComputeInstance{}, fmt.Errorf("docker: inspect %s: %w", idOrName, err)
	}
	return r.instance(res.Container), nil
}

// ListComputes implements core.ComputeRuntime.
func (r *Runtime) ListComputes(ctx context.Context) ([]core.ComputeInstance, error) {
	res, err := r.api.ContainerList(ctx, client.ContainerListOptions{
		All:     true,
		Filters: make(client.Filters).Add("label", LabelInstance+"="+r.cfg.Instance),
	})
	if err != nil {
		return nil, fmt.Errorf("docker: list computes: %w", err)
	}
	out := make([]core.ComputeInstance, 0, len(res.Items))
	for _, s := range res.Items {
		inst, err := r.inspect(ctx, s.ID)
		if errors.Is(err, core.ErrNotFound) {
			continue // removed since the list
		}
		if err != nil {
			return nil, err
		}
		out = append(out, inst)
	}
	slices.SortFunc(out, func(a, b core.ComputeInstance) int { return strings.Compare(a.EndpointID, b.EndpointID) })
	return out, nil
}

// ResizeCompute implements core.ComputeRuntime. Containers do not
// autoscale and compute_ctl takes its sizes from the spec, so new bounds
// change nothing unless EnforceLimits caps the container at the maximum
// CU; a different maximum then needs a new container.
func (r *Runtime) ResizeCompute(ctx context.Context, endpointID, computeID string, b computeplan.Bounds) error {
	name := r.containerName(endpointID)
	res, err := r.api.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if isNotFound(err) || (err == nil && (!r.owns(res.Container) || res.Container.Config.Labels[LabelComputeID] != computeID)) {
		return fmt.Errorf("docker: compute %s of %s: %w", computeID, name, core.ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("docker: inspect %s: %w", name, err)
	}
	if !r.cfg.EnforceLimits {
		return nil
	}
	h := res.Container.HostConfig
	if h != nil && h.NanoCPUs == int64(float64(b.Max)*1e9) && h.Memory == b.Max.RAMBytes() {
		return nil
	}
	return fmt.Errorf("docker: %s is capped at its old maximum CU: %w", name, core.ErrRestartRequired)
}

// instance converts a container to the runtime-neutral view.
func (r *Runtime) instance(c container.InspectResponse) core.ComputeInstance {
	labels := map[string]string{}
	inst := core.ComputeInstance{Phase: core.ComputePhasePending}
	if c.Config != nil {
		labels = maps.Clone(c.Config.Labels)
		inst.Image = c.Config.Image
	}
	inst.EndpointID, inst.ProjectID = labels[LabelEndpoint], labels[LabelProject]
	inst.BranchID, inst.ComputeID = labels[LabelBranch], labels[LabelComputeID]
	if s := c.State; s != nil {
		inst.Phase, inst.Error = phase(s)
		if t, err := time.Parse(time.RFC3339Nano, s.StartedAt); err == nil && !t.IsZero() && t.Year() > 1 {
			inst.StartedAt = t.UTC()
		}
	}
	if inst.Phase == core.ComputePhaseRunning {
		inst.PostgresAddr = r.address(c, PostgresPort)
		inst.HTTPAddr = r.address(c, HTTPPort)
	}
	return inst
}

func phase(s *container.State) (core.ComputePhase, string) {
	switch s.Status {
	case container.StateRunning, container.StatePaused:
		return core.ComputePhaseRunning, ""
	case container.StateCreated, container.StateRestarting:
		return core.ComputePhasePending, ""
	case container.StateExited:
		switch {
		case s.OOMKilled:
			return core.ComputePhaseFailed, "out of memory"
		case s.ExitCode != 0:
			return core.ComputePhaseFailed, cmp(s.Error, fmt.Sprintf("compute_ctl exited with code %d", s.ExitCode))
		}
		return core.ComputePhaseSucceeded, ""
	}
	// dead, removing
	return core.ComputePhaseFailed, cmp(s.Error, "container is "+string(s.Status))
}

// address is where port of c is reachable: the published host port, or the
// container's IP on the configured network.
func (r *Runtime) address(c container.InspectResponse, port int) string {
	ns := c.NetworkSettings
	if ns == nil {
		return ""
	}
	if r.cfg.PublishPorts {
		for _, b := range ns.Ports[tcpPort(port)] {
			if b.HostPort != "" {
				ip := r.cfg.HostIP
				if b.HostIP.IsValid() && !b.HostIP.IsUnspecified() {
					ip = b.HostIP.String()
				}
				return net.JoinHostPort(ip, b.HostPort)
			}
		}
		return ""
	}
	nets := []string{r.cfg.Network}
	if r.cfg.Network == "" {
		nets = []string{"bridge"}
	}
	nets = append(nets, slices.Sorted(maps.Keys(ns.Networks))...)
	for _, n := range nets {
		if ep := ns.Networks[n]; ep != nil && ep.IPAddress.IsValid() {
			return net.JoinHostPort(ep.IPAddress.String(), strconv.Itoa(port))
		}
	}
	return ""
}
