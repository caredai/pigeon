package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/netip"
	"strconv"
	"strings"
	"sync"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

type notFoundError struct{ what string }

func (e notFoundError) Error() string { return "no such " + e.what }
func (notFoundError) NotFound()       {}

// fakeAPI is an in-memory Docker Engine: containers by ID, images by
// reference. Started containers get an IP on their network and, when
// published, host ports from 40000 up.
type fakeAPI struct {
	mu         sync.Mutex
	containers map[string]*container.InspectResponse
	images     map[string]bool
	pullable   map[string]bool
	calls      []string
	nextID     int
	nextPort   int
	failStart  error
	// onCreate, if set, runs at the start of ContainerCreate, outside the
	// lock; tests use it to let a concurrent caller in.
	onCreate func()
}

func newFakeAPI(images ...string) *fakeAPI {
	f := &fakeAPI{containers: map[string]*container.InspectResponse{}, images: map[string]bool{}, pullable: map[string]bool{}, nextPort: 40000}
	for _, i := range images {
		f.images[i] = true
	}
	return f
}

func (f *fakeAPI) record(format string, args ...any) {
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
}

// find resolves an ID or a name.
func (f *fakeAPI) find(idOrName string) *container.InspectResponse {
	if c, ok := f.containers[idOrName]; ok {
		return c
	}
	for _, c := range f.containers {
		if strings.TrimPrefix(c.Name, "/") == idOrName {
			return c
		}
	}
	return nil
}

func (f *fakeAPI) ContainerCreate(_ context.Context, o client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
	if hook := f.onCreate; hook != nil {
		f.onCreate = nil
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("create %s", o.Name)
	if f.find(o.Name) != nil {
		// The Docker client maps 409 to errdefs.ErrConflict.
		return client.ContainerCreateResult{}, fmt.Errorf("conflict: name in use: %w", errdefs.ErrConflict)
	}
	if !f.images[o.Config.Image] {
		return client.ContainerCreateResult{}, notFoundError{"image " + o.Config.Image}
	}
	f.nextID++
	id := fmt.Sprintf("c%03d", f.nextID)
	cfg := *o.Config
	f.containers[id] = &container.InspectResponse{
		ID: id, Name: "/" + o.Name, Config: &cfg, HostConfig: o.HostConfig,
		State:           &container.State{Status: container.StateCreated, StartedAt: "0001-01-01T00:00:00Z"},
		NetworkSettings: &container.NetworkSettings{Ports: network.PortMap{}, Networks: map[string]*network.EndpointSettings{}},
	}
	return client.ContainerCreateResult{ID: id}, nil
}

func (f *fakeAPI) ContainerStart(_ context.Context, id string, _ client.ContainerStartOptions) (client.ContainerStartResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("start %s", id)
	if f.failStart != nil {
		return client.ContainerStartResult{}, f.failStart
	}
	c := f.find(id)
	if c == nil {
		return client.ContainerStartResult{}, notFoundError{"container " + id}
	}
	c.State = &container.State{Status: container.StateRunning, Running: true, StartedAt: "2026-12-07T12:00:00.5Z"}
	netName := string(c.HostConfig.NetworkMode)
	if netName == "" {
		netName = "bridge"
	}
	c.NetworkSettings.Networks[netName] = &network.EndpointSettings{IPAddress: netip.MustParseAddr("172.18.0." + strconv.Itoa(1+f.nextID))}
	for p, bs := range c.HostConfig.PortBindings {
		for _, b := range bs {
			f.nextPort++
			c.NetworkSettings.Ports[p] = append(c.NetworkSettings.Ports[p], network.PortBinding{HostIP: b.HostIP, HostPort: strconv.Itoa(f.nextPort)})
		}
	}
	return client.ContainerStartResult{}, nil
}

func (f *fakeAPI) ContainerInspect(_ context.Context, id string, _ client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.find(id)
	if c == nil {
		return client.ContainerInspectResult{}, notFoundError{"container " + id}
	}
	return client.ContainerInspectResult{Container: *c}, nil
}

func (f *fakeAPI) ContainerStop(_ context.Context, id string, o client.ContainerStopOptions) (client.ContainerStopResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	timeout := -1
	if o.Timeout != nil {
		timeout = *o.Timeout
	}
	f.record("stop %s timeout=%d", id, timeout)
	c := f.find(id)
	if c == nil {
		return client.ContainerStopResult{}, notFoundError{"container " + id}
	}
	c.State = &container.State{Status: container.StateExited, StartedAt: c.State.StartedAt}
	return client.ContainerStopResult{}, nil
}

func (f *fakeAPI) ContainerRemove(_ context.Context, id string, o client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("remove %s force=%v volumes=%v", id, o.Force, o.RemoveVolumes)
	c := f.find(id)
	if c == nil {
		return client.ContainerRemoveResult{}, notFoundError{"container " + id}
	}
	delete(f.containers, c.ID)
	return client.ContainerRemoveResult{}, nil
}

func (f *fakeAPI) ContainerList(_ context.Context, o client.ContainerListOptions) (client.ContainerListResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []container.Summary
	for id, c := range f.containers {
		match := true
		for want := range o.Filters["label"] {
			k, v, _ := strings.Cut(want, "=")
			if c.Config.Labels[k] != v {
				match = false
			}
		}
		if match && (o.All || c.State.Running) {
			out = append(out, container.Summary{ID: id, Labels: c.Config.Labels})
		}
	}
	return client.ContainerListResult{Items: out}, nil
}

func (f *fakeAPI) ContainerKill(_ context.Context, id string, o client.ContainerKillOptions) (client.ContainerKillResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("kill %s %s", id, o.Signal)
	if f.find(id) == nil {
		return client.ContainerKillResult{}, notFoundError{"container " + id}
	}
	return client.ContainerKillResult{}, nil
}

func (f *fakeAPI) ImageInspect(_ context.Context, ref string, _ ...client.ImageInspectOption) (client.ImageInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.images[ref] {
		return client.ImageInspectResult{}, notFoundError{"image " + ref}
	}
	return client.ImageInspectResult{}, nil
}

func (f *fakeAPI) ImagePull(_ context.Context, ref string, _ client.ImagePullOptions) (client.ImagePullResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("pull %s", ref)
	if !f.pullable[ref] {
		return nil, errors.New("pull access denied")
	}
	f.images[ref] = true
	return pullResponse{io.NopCloser(strings.NewReader(""))}, nil
}

type pullResponse struct{ io.ReadCloser }

func (pullResponse) JSONMessages(context.Context) iter.Seq2[jsonstream.Message, error] {
	return func(func(jsonstream.Message, error) bool) {}
}
func (pullResponse) Wait(context.Context) error { return nil }

func (f *fakeAPI) callLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

// exit marks the endpoint's container as exited.
func (f *fakeAPI) exit(name string, code int, oom bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.find(name)
	c.State = &container.State{Status: container.StateExited, ExitCode: code, OOMKilled: oom, StartedAt: c.State.StartedAt}
}
