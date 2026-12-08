package docker

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/caredai/pigeon/libs/core"
)

// Labels on Data API containers. They carry their own instance label, so
// ListComputes never sees them.
const (
	LabelDataAPIInstance = "pigeon.data-api.instance"
	LabelConfigHash      = "pigeon.config-hash"
)

// Defaults for the zero fields of DataAPIConfig.
const (
	DefaultDataAPIImage      = "postgrest/postgrest:v16.7"
	DefaultDataAPINamePrefix = "pigeon-data-api-"
)

// Ports inside the PostgREST container; PGRST_SERVER_PORT and
// PGRST_ADMIN_SERVER_PORT must match.
const (
	DataAPIPort      = 3000
	DataAPIAdminPort = 3001
)

// DataAPIConfig configures a DataAPIRuntime.
type DataAPIConfig struct {
	// Image is the default PostgREST image; DataAPILaunch.Image overrides
	// it.
	Image string
	// Network is the Docker network the containers join; it must reach the
	// proxy, and Pigeon must reach the containers on it unless
	// PublishPorts is set.
	Network      string
	PublishPorts bool
	HostIP       string
	Instance     string
	NamePrefix   string
	StopTimeout  time.Duration
	// PullImages pulls a missing image (PostgREST's is about 20 MB).
	PullImages bool
}

// DataAPIRuntime is the Docker core.DataAPIRuntime: one PostgREST
// container per branch, configured through PGRST_* variables.
type DataAPIRuntime struct {
	rt  *Runtime
	cfg DataAPIConfig
}

var _ core.DataAPIRuntime = (*DataAPIRuntime)(nil)

// NewDataAPI returns a DataAPIRuntime on api.
func NewDataAPI(api API, cfg DataAPIConfig) (*DataAPIRuntime, error) {
	if cfg.Image == "" {
		cfg.Image = DefaultDataAPIImage
	}
	if cfg.NamePrefix == "" {
		cfg.NamePrefix = DefaultDataAPINamePrefix
	}
	rt, err := New(api, Config{
		Image: cfg.Image, Network: cfg.Network, PublishPorts: cfg.PublishPorts, HostIP: cfg.HostIP,
		Instance: cfg.Instance, NamePrefix: cfg.NamePrefix, StopTimeout: cfg.StopTimeout, PullImages: cfg.PullImages,
	})
	if err != nil {
		return nil, err
	}
	// Take the defaults New filled in.
	cfg.Instance, cfg.HostIP, cfg.StopTimeout = rt.cfg.Instance, rt.cfg.HostIP, rt.cfg.StopTimeout
	return &DataAPIRuntime{rt: rt, cfg: cfg}, nil
}

// NewDataAPIFromEnv returns a DataAPIRuntime on a Docker client
// configured from the environment, and the client so the caller can close
// it.
func NewDataAPIFromEnv(cfg DataAPIConfig) (*DataAPIRuntime, *client.Client, error) {
	c, err := client.New(client.FromEnv)
	if err != nil {
		return nil, nil, fmt.Errorf("docker: %w", err)
	}
	r, err := NewDataAPI(c, cfg)
	if err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	return r, c, nil
}

func (r *DataAPIRuntime) name(branchID string) string { return r.cfg.NamePrefix + branchID }

func (r *DataAPIRuntime) owns(c container.InspectResponse) bool {
	return c.Config != nil && c.Config.Labels[LabelDataAPIInstance] == r.cfg.Instance
}

// envName is PostgREST's variable for a configuration key:
// db-anon-role is PGRST_DB_ANON_ROLE.
func envName(key string) string {
	return "PGRST_" + strings.ToUpper(strings.ReplaceAll(key, "-", "_"))
}

// ApplyDataAPI implements core.DataAPIRuntime. A live container with the
// same configuration hash is kept; any other is replaced.
func (r *DataAPIRuntime) ApplyDataAPI(ctx context.Context, l core.DataAPILaunch) (core.DataAPIInstance, error) {
	if l.BranchID == "" || l.ProjectID == "" {
		return core.DataAPIInstance{}, fmt.Errorf("docker: incomplete data api launch for branch %q: %w", l.BranchID, core.ErrInvalidArgument)
	}
	inst, err := r.apply(ctx, l)
	if errdefs.IsConflict(err) {
		inst, err = r.apply(ctx, l)
	}
	return inst, err
}

func (r *DataAPIRuntime) apply(ctx context.Context, l core.DataAPILaunch) (core.DataAPIInstance, error) {
	name, hash := r.name(l.BranchID), l.Hash()
	cur, err := r.rt.api.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	switch {
	case isNotFound(err):
	case err != nil:
		return core.DataAPIInstance{}, fmt.Errorf("docker: inspect %s: %w", name, err)
	case !r.owns(cur.Container):
		return core.DataAPIInstance{}, fmt.Errorf("docker: container %s is not managed by instance %q", name, r.cfg.Instance)
	case cur.Container.Config.Labels[LabelConfigHash] == hash && isLive(cur.Container.State):
		if cur.Container.State.Status == container.StateCreated {
			if _, err := r.rt.api.ContainerStart(ctx, cur.Container.ID, client.ContainerStartOptions{}); err != nil {
				return core.DataAPIInstance{}, fmt.Errorf("docker: start %s: %w", name, err)
			}
		}
		return r.inspect(ctx, cur.Container.ID)
	default:
		if err := r.rt.remove(ctx, cur.Container.ID); err != nil {
			return core.DataAPIInstance{}, err
		}
	}
	image := cmp(l.Image, r.cfg.Image)
	if err := r.rt.ensureImage(ctx, image); err != nil {
		return core.DataAPIInstance{}, err
	}
	created, err := r.rt.api.ContainerCreate(ctx, r.createOptions(l, name, image, hash))
	if err != nil {
		return core.DataAPIInstance{}, fmt.Errorf("docker: create %s: %w", name, err)
	}
	if _, err := r.rt.api.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		_ = r.rt.remove(context.WithoutCancel(ctx), created.ID)
		return core.DataAPIInstance{}, fmt.Errorf("docker: start %s: %w", name, err)
	}
	return r.inspect(ctx, created.ID)
}

func (r *DataAPIRuntime) createOptions(l core.DataAPILaunch, name, image, hash string) client.ContainerCreateOptions {
	env := make([]string, 0, len(l.Config)+len(l.Secrets))
	for _, m := range []map[string]string{l.Config, l.Secrets} {
		for k, v := range m {
			env = append(env, envName(k)+"="+v)
		}
	}
	sort.Strings(env)
	cfg := &container.Config{
		Image: image,
		Env:   env,
		Labels: map[string]string{
			LabelDataAPIInstance: r.cfg.Instance,
			LabelProject:         l.ProjectID,
			LabelBranch:          l.BranchID,
			LabelConfigHash:      hash,
		},
		ExposedPorts: network.PortSet{tcpPort(DataAPIPort): {}, tcpPort(DataAPIAdminPort): {}},
	}
	host := &container.HostConfig{RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyOnFailure, MaximumRetryCount: 5}}
	if r.cfg.Network != "" {
		host.NetworkMode = container.NetworkMode(r.cfg.Network)
	}
	if r.cfg.PublishPorts {
		hostIP := netip.MustParseAddr(r.cfg.HostIP)
		host.PortBindings = network.PortMap{}
		for _, p := range []int{DataAPIPort, DataAPIAdminPort} {
			host.PortBindings[tcpPort(p)] = []network.PortBinding{{HostIP: hostIP}}
		}
	}
	return client.ContainerCreateOptions{Name: name, Config: cfg, HostConfig: host}
}

// InspectDataAPI implements core.DataAPIRuntime.
func (r *DataAPIRuntime) InspectDataAPI(ctx context.Context, branchID string) (core.DataAPIInstance, error) {
	return r.inspect(ctx, r.name(branchID))
}

func (r *DataAPIRuntime) inspect(ctx context.Context, idOrName string) (core.DataAPIInstance, error) {
	res, err := r.rt.api.ContainerInspect(ctx, idOrName, client.ContainerInspectOptions{})
	if isNotFound(err) || (err == nil && !r.owns(res.Container)) {
		return core.DataAPIInstance{}, fmt.Errorf("docker: data api %s: %w", idOrName, core.ErrNotFound)
	}
	if err != nil {
		return core.DataAPIInstance{}, fmt.Errorf("docker: inspect %s: %w", idOrName, err)
	}
	c := res.Container
	labels := c.Config.Labels
	inst := core.DataAPIInstance{
		ProjectID: labels[LabelProject], BranchID: labels[LabelBranch], ConfigHash: labels[LabelConfigHash],
		Phase: core.ComputePhasePending,
	}
	if s := c.State; s != nil {
		inst.Phase, inst.Error = phase(s)
		if inst.Phase == core.ComputePhaseFailed && s.ExitCode != 0 && s.Error == "" {
			inst.Error = "postgrest exited with code " + strconv.Itoa(s.ExitCode)
		}
	}
	if inst.Phase == core.ComputePhaseRunning {
		inst.Addr = r.rt.address(c, DataAPIPort)
		inst.AdminAddr = r.rt.address(c, DataAPIAdminPort)
	}
	return inst, nil
}

// ReloadDataAPISchema implements core.DataAPIRuntime: SIGUSR1 makes
// PostgREST reload its schema cache.
func (r *DataAPIRuntime) ReloadDataAPISchema(ctx context.Context, branchID string) error {
	name := r.name(branchID)
	if _, err := r.inspect(ctx, name); err != nil {
		return err
	}
	if _, err := r.rt.api.ContainerKill(ctx, name, client.ContainerKillOptions{Signal: "SIGUSR1"}); err != nil {
		if isNotFound(err) {
			return fmt.Errorf("docker: data api %s: %w", name, core.ErrNotFound)
		}
		return fmt.Errorf("docker: signal %s: %w", name, err)
	}
	return nil
}

// StopDataAPI implements core.DataAPIRuntime; a missing container is not
// an error.
func (r *DataAPIRuntime) StopDataAPI(ctx context.Context, branchID string) error {
	name := r.name(branchID)
	cur, err := r.rt.api.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("docker: inspect %s: %w", name, err)
	}
	if !r.owns(cur.Container) {
		return fmt.Errorf("docker: container %s is not managed by instance %q", name, r.cfg.Instance)
	}
	return r.rt.remove(ctx, cur.Container.ID)
}

// ListDataAPIs implements core.DataAPIRuntime.
func (r *DataAPIRuntime) ListDataAPIs(ctx context.Context) ([]core.DataAPIInstance, error) {
	res, err := r.rt.api.ContainerList(ctx, client.ContainerListOptions{
		All:     true,
		Filters: make(client.Filters).Add("label", LabelDataAPIInstance+"="+r.cfg.Instance),
	})
	if err != nil {
		return nil, fmt.Errorf("docker: list data apis: %w", err)
	}
	out := make([]core.DataAPIInstance, 0, len(res.Items))
	for _, s := range res.Items {
		inst, err := r.inspect(ctx, s.ID)
		if errors.Is(err, core.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, inst)
	}
	slices.SortFunc(out, func(a, b core.DataAPIInstance) int { return strings.Compare(a.BranchID, b.BranchID) })
	return out, nil
}
