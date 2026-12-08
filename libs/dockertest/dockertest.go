// Package dockertest gives the gated integration tests their PostgreSQL
// and Valkey (architecture §3). It talks to the Docker Engine API with the
// standard library only, and never pulls: a test that has neither a URL
// nor a local image skips.
//
// Each helper returns, in order of preference:
//
//  1. the URL in its environment variable (PIGEON_TEST_DATABASE_URL,
//     PIGEON_TEST_VALKEY_URL), as the tests always accepted;
//  2. with PIGEON_TEST_DOCKER=1, a throwaway container from an image that
//     is already present locally (PIGEON_TEST_POSTGRES_IMAGE, default
//     postgres:17; PIGEON_TEST_VALKEY_IMAGE, default valkey/valkey:8),
//     published on 127.0.0.1 only;
//  3. otherwise the test is skipped.
//
// Containers are labeled pigeon.dockertest=1. A package whose TestMain
// calls Run shares one container per image across its tests and removes
// them when the tests finish; without Run, every test gets its own
// container, removed by t.Cleanup. Containers a killed test run leaves
// behind can be removed with
//
//	docker rm -f $(docker ps -aq --filter label=pigeon.dockertest=1)
package dockertest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// Environment variables.
const (
	EnvDatabaseURL   = "PIGEON_TEST_DATABASE_URL"
	EnvValkeyURL     = "PIGEON_TEST_VALKEY_URL"
	EnvDocker        = "PIGEON_TEST_DOCKER"
	EnvPostgresImage = "PIGEON_TEST_POSTGRES_IMAGE"
	EnvValkeyImage   = "PIGEON_TEST_VALKEY_IMAGE"
)

// Default images; they are used only if already pulled.
const (
	DefaultPostgresImage = "postgres:17"
	DefaultValkeyImage   = "valkey/valkey:8"
)

// Label marks the containers this package starts.
const Label = "pigeon.dockertest"

// ReadyTimeout bounds how long a container may take to accept connections.
var ReadyTimeout = 60 * time.Second

// Spec describes a container.
type Spec struct {
	Image string
	Env   []string
	// Entrypoint, if set, replaces the image's entrypoint.
	Entrypoint []string
	Cmd        []string
	// Port is the container's TCP port, published on a random port of
	// 127.0.0.1.
	Port int
	// Ready runs in the container until it exits 0.
	Ready []string
	// URL turns the published "127.0.0.1:port" into the URL tests use.
	URL func(hostPort string) string
}

const postgresPassword = "pigeon"

// PostgresSpec runs image with a disposable, non-durable database.
func PostgresSpec(image string) Spec {
	return Spec{
		Image: image,
		Env:   []string{"POSTGRES_PASSWORD=" + postgresPassword},
		Cmd:   []string{"postgres", "-c", "fsync=off", "-c", "synchronous_commit=off", "-c", "full_page_writes=off"},
		Port:  5432,
		// The entrypoint's init server listens on the Unix socket only, so
		// a TCP check passes only once the real server runs.
		Ready: []string{"pg_isready", "-h", "127.0.0.1", "-U", "postgres"},
		URL: func(hp string) string {
			return "postgres://postgres:" + postgresPassword + "@" + hp + "/postgres?sslmode=disable"
		},
	}
}

// ValkeySpec runs image without persistence.
func ValkeySpec(image string) Spec {
	return Spec{
		Image: image,
		Cmd:   []string{"valkey-server", "--save", "", "--appendonly", "no"},
		Port:  6379,
		Ready: []string{"valkey-cli", "ping"},
		URL:   func(hp string) string { return "redis://" + hp },
	}
}

// Postgres returns the URL of a PostgreSQL server the test may write to.
func Postgres(t testing.TB) string {
	t.Helper()
	return resolve(t, EnvDatabaseURL, PostgresSpec(envOr(EnvPostgresImage, DefaultPostgresImage)))
}

// Valkey returns the URL (redis://host:port) of a Valkey server.
func Valkey(t testing.TB) string {
	t.Helper()
	return resolve(t, EnvValkeyURL, ValkeySpec(envOr(EnvValkeyImage, DefaultValkeyImage)))
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func resolve(t testing.TB, urlEnv string, spec Spec) string {
	t.Helper()
	if u := os.Getenv(urlEnv); u != "" {
		return u
	}
	if os.Getenv(EnvDocker) != "1" {
		t.Skipf("%s not set (or set %s=1 to start %s from a local image)", urlEnv, EnvDocker, spec.Image)
	}
	if shared.managed() {
		u, err := shared.get(spec)
		if err != nil {
			skipOrFail(t, err)
		}
		return u
	}
	c, err := Start(context.Background(), spec)
	if err != nil {
		skipOrFail(t, err)
	}
	t.Cleanup(func() {
		if err := c.Remove(context.Background()); err != nil {
			t.Logf("dockertest: %v", err)
		}
	})
	return c.URL
}

// ErrUnavailable means there is no Docker daemon or no local image. Tests
// skip on it; any other error fails them.
var ErrUnavailable = errors.New("dockertest: unavailable")

func skipOrFail(t testing.TB, err error) {
	t.Helper()
	if errors.Is(err, ErrUnavailable) {
		t.Skip(err)
	}
	t.Fatal(err)
}

// Run runs the package's tests with containers shared across them and
// removes the containers afterwards. Call it from TestMain:
//
//	func TestMain(m *testing.M) { os.Exit(dockertest.Run(m)) }
func Run(m *testing.M) int {
	shared.mu.Lock()
	shared.on = true
	shared.mu.Unlock()
	code := m.Run()
	if err := shared.removeAll(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	return code
}

var shared pool

// pool holds the containers Run shares, one per image.
type pool struct {
	mu   sync.Mutex
	on   bool
	byID map[string]*entry
}

type entry struct {
	once sync.Once
	c    *Container
	err  error
}

func (p *pool) managed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.on
}

func (p *pool) get(spec Spec) (string, error) {
	p.mu.Lock()
	if p.byID == nil {
		p.byID = map[string]*entry{}
	}
	e := p.byID[spec.Image]
	if e == nil {
		e = &entry{}
		p.byID[spec.Image] = e
	}
	p.mu.Unlock()
	e.once.Do(func() { e.c, e.err = Start(context.Background(), spec) })
	if e.err != nil {
		return "", e.err
	}
	return e.c.URL, nil
}

func (p *pool) removeAll(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	var errs []error
	for _, e := range p.byID {
		if e.c != nil {
			errs = append(errs, e.c.Remove(ctx))
		}
	}
	p.byID = nil
	return errors.Join(errs...)
}

// Container is a started container.
type Container struct {
	ID string
	// HostPort is the published "127.0.0.1:port".
	HostPort string
	// URL is Spec.URL(HostPort).
	URL string
	cli *client
}

// Start creates and starts a container from a local image and waits until
// it is ready. It returns ErrUnavailable when there is no Docker daemon or
// the image is not present locally; it never pulls.
func Start(ctx context.Context, spec Spec) (*Container, error) {
	cli, err := newClient()
	if err != nil {
		return nil, err
	}
	if err := cli.do(ctx, http.MethodGet, "/images/"+spec.Image+"/json", nil, nil); err != nil {
		var se *statusError
		if errors.As(err, &se) && se.code == http.StatusNotFound {
			return nil, fmt.Errorf("%w: image %s is not present locally (dockertest never pulls)", ErrUnavailable, spec.Image)
		}
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	port := fmt.Sprintf("%d/tcp", spec.Port)
	create := map[string]any{
		"Image":        spec.Image,
		"Env":          spec.Env,
		"Cmd":          spec.Cmd,
		"Labels":       map[string]string{Label: "1"},
		"Entrypoint":   spec.Entrypoint,
		"ExposedPorts": map[string]any{port: struct{}{}},
		"HostConfig": map[string]any{
			"PortBindings": map[string]any{port: []map[string]string{{"HostIp": "127.0.0.1", "HostPort": ""}}},
		},
	}
	var created struct{ ID string }
	if err := cli.do(ctx, http.MethodPost, "/containers/create", create, &created); err != nil {
		return nil, fmt.Errorf("dockertest: create %s: %w", spec.Image, err)
	}
	c := &Container{ID: created.ID, cli: cli}
	fail := func(err error) (*Container, error) {
		_ = c.Remove(context.Background())
		return nil, err
	}
	if err := cli.do(ctx, http.MethodPost, "/containers/"+c.ID+"/start", nil, nil); err != nil {
		return fail(fmt.Errorf("dockertest: start %s: %w", spec.Image, err))
	}
	var insp struct {
		NetworkSettings struct {
			Ports map[string][]struct{ HostIP, HostPort string }
		}
	}
	if err := cli.do(ctx, http.MethodGet, "/containers/"+c.ID+"/json", nil, &insp); err != nil {
		return fail(fmt.Errorf("dockertest: inspect %s: %w", spec.Image, err))
	}
	bindings := insp.NetworkSettings.Ports[port]
	if len(bindings) == 0 || bindings[0].HostPort == "" {
		return fail(fmt.Errorf("dockertest: %s published no port for %s", spec.Image, port))
	}
	c.HostPort = net.JoinHostPort("127.0.0.1", bindings[0].HostPort)
	c.URL = spec.URL(c.HostPort)
	if err := c.waitReady(ctx, spec.Ready); err != nil {
		return fail(fmt.Errorf("dockertest: %s: %w", spec.Image, err))
	}
	return c, nil
}

// waitReady runs cmd in the container until it exits 0.
func (c *Container) waitReady(ctx context.Context, cmd []string) error {
	ctx, cancel := context.WithTimeout(ctx, ReadyTimeout)
	defer cancel()
	for {
		code, err := c.exec(ctx, cmd)
		if err == nil && code == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("not ready after %v (%v exited %d): %w", ReadyTimeout, cmd, code, errors.Join(err, ctx.Err()))
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (c *Container) exec(ctx context.Context, cmd []string) (int, error) {
	var created struct{ ID string }
	if err := c.cli.do(ctx, http.MethodPost, "/containers/"+c.ID+"/exec",
		map[string]any{"Cmd": cmd, "AttachStdout": true, "AttachStderr": true}, &created); err != nil {
		return -1, err
	}
	// A non-detached start returns once the command exits.
	if err := c.cli.do(ctx, http.MethodPost, "/exec/"+created.ID+"/start", map[string]any{"Detach": false}, nil); err != nil {
		return -1, err
	}
	var insp struct {
		Running  bool
		ExitCode int
	}
	if err := c.cli.do(ctx, http.MethodGet, "/exec/"+created.ID+"/json", nil, &insp); err != nil {
		return -1, err
	}
	if insp.Running {
		return -1, errors.New("still running")
	}
	return insp.ExitCode, nil
}

// Remove force-removes the container and its anonymous volumes.
func (c *Container) Remove(ctx context.Context) error {
	err := c.cli.do(ctx, http.MethodDelete, "/containers/"+c.ID+"?force=true&v=true", nil, nil)
	var se *statusError
	if errors.As(err, &se) && se.code == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("dockertest: remove %s: %w", c.ID, err)
	}
	return nil
}

// client is a minimal Docker Engine API client.
type client struct {
	hc   *http.Client
	base string
}

// MissingImages returns those of images that are not present locally. It
// never pulls. Without a reachable Docker daemon it returns an error
// wrapping ErrUnavailable.
func MissingImages(ctx context.Context, images ...string) ([]string, error) {
	c, err := newClient()
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, image := range images {
		err := c.do(ctx, http.MethodGet, "/images/"+image+"/json", nil, nil)
		var se *statusError
		switch {
		case errors.As(err, &se) && se.code == http.StatusNotFound:
			missing = append(missing, image)
		case err != nil:
			return nil, fmt.Errorf("%w: inspect image %s: %w", ErrUnavailable, image, err)
		}
	}
	return missing, nil
}

// newClient connects to DOCKER_HOST (unix:// or tcp://, without TLS) or
// the default Unix socket.
func newClient() (*client, error) {
	host := os.Getenv("DOCKER_HOST")
	if host == "" {
		host = "unix:///var/run/docker.sock"
	}
	u, err := url.Parse(host)
	if err != nil {
		return nil, fmt.Errorf("%w: DOCKER_HOST %q: %w", ErrUnavailable, host, err)
	}
	switch u.Scheme {
	case "unix":
		path := u.Path
		if _, err := os.Stat(path); err != nil {
			return nil, fmt.Errorf("%w: no Docker socket: %w", ErrUnavailable, err)
		}
		tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		}}
		return &client{hc: &http.Client{Transport: tr}, base: "http://docker"}, nil
	case "tcp":
		if os.Getenv("DOCKER_TLS_VERIFY") != "" {
			return nil, fmt.Errorf("%w: DOCKER_TLS_VERIFY is not supported", ErrUnavailable)
		}
		return &client{hc: &http.Client{}, base: "http://" + u.Host}, nil
	}
	return nil, fmt.Errorf("%w: unsupported DOCKER_HOST %q", ErrUnavailable, host)
}

type statusError struct {
	code int
	msg  string
}

func (e *statusError) Error() string { return fmt.Sprintf("docker API %d: %s", e.code, e.msg) }

func (c *client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var m struct{ Message string }
		msg := strings.TrimSpace(string(b))
		if json.Unmarshal(b, &m) == nil && m.Message != "" {
			msg = m.Message
		}
		return &statusError{code: resp.StatusCode, msg: msg}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Event is a Docker container event (GET /events).
type Event struct {
	// Action is "create", "start", "die", "destroy", ...
	Action string
	// ID is the container ID and Attributes its labels and name.
	ID         string
	Attributes map[string]string
	Time       time.Time
}

// ContainerEvents returns the container events between since and until
// (both inclusive, to the nanosecond) whose
// containers carry every label in labels ("key=value"). It reads past
// events only, so until should not be in the future. Without a reachable
// Docker daemon it returns an error wrapping ErrUnavailable.
func ContainerEvents(ctx context.Context, since, until time.Time, labels ...string) ([]Event, error) {
	c, err := newClient()
	if err != nil {
		return nil, err
	}
	return c.containerEvents(ctx, since, until, labels)
}

// timestamp formats t as the Docker API's seconds.nanoseconds: whole
// seconds would drop the events of until's last second.
func timestamp(t time.Time) string {
	return fmt.Sprintf("%d.%09d", t.Unix(), t.Nanosecond())
}

func (c *client) containerEvents(ctx context.Context, since, until time.Time, labels []string) ([]Event, error) {
	filters, err := json.Marshal(map[string][]string{"type": {"container"}, "label": labels})
	if err != nil {
		return nil, err
	}
	q := url.Values{
		"since":   {timestamp(since)},
		"until":   {timestamp(until)},
		"filters": {string(filters)},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/events?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: events: %w", ErrUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, &statusError{code: resp.StatusCode, msg: strings.TrimSpace(string(b))}
	}
	// The body is a stream of JSON objects, which ends at until.
	var out []Event
	dec := json.NewDecoder(resp.Body)
	for {
		var m struct {
			Action string
			Actor  struct {
				ID         string
				Attributes map[string]string
			}
			TimeNano int64 `json:"timeNano"`
		}
		err := dec.Decode(&m)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("events: %w", err)
		}
		out = append(out, Event{Action: m.Action, ID: m.Actor.ID, Attributes: m.Actor.Attributes, Time: time.Unix(0, m.TimeNano)})
	}
}
