package dockertest_test

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/dockertest"
)

// The helpers skip unless asked to start containers.
func TestSkipsWithoutOptIn(t *testing.T) {
	if os.Getenv(dockertest.EnvDocker) == "1" || os.Getenv(dockertest.EnvValkeyURL) != "" {
		t.Skip("opted in")
	}
	var skipped bool
	t.Run("valkey", func(t *testing.T) {
		defer func() { skipped = t.Skipped() }()
		dockertest.Valkey(t)
	})
	if !skipped {
		t.Error("Valkey did not skip")
	}
}

func TestURLFromEnvironment(t *testing.T) {
	t.Setenv(dockertest.EnvDatabaseURL, "postgres://example/db")
	if got := dockertest.Postgres(t); got != "postgres://example/db" {
		t.Errorf("got %q", got)
	}
}

func TestMissingImageIsUnavailable(t *testing.T) {
	_, err := dockertest.Start(context.Background(), dockertest.ValkeySpec("pigeon.invalid/dockertest-missing:none"))
	if !errors.Is(err, dockertest.ErrUnavailable) {
		t.Errorf("got %v", err)
	}
}

func TestUnsupportedDockerHost(t *testing.T) {
	t.Setenv("DOCKER_HOST", "ssh://example")
	if _, err := dockertest.Start(context.Background(), dockertest.ValkeySpec("x")); !errors.Is(err, dockertest.ErrUnavailable) {
		t.Errorf("got %v", err)
	}
}

// With PIGEON_TEST_DOCKER=1 and the images present, the containers come
// up and accept connections.
func TestContainers(t *testing.T) {
	if os.Getenv(dockertest.EnvDocker) != "1" {
		t.Skip(dockertest.EnvDocker + " not set")
	}
	t.Setenv(dockertest.EnvValkeyURL, "")
	t.Setenv(dockertest.EnvDatabaseURL, "")
	for name, get := range map[string]func(testing.TB) string{"postgres": dockertest.Postgres, "valkey": dockertest.Valkey} {
		t.Run(name, func(t *testing.T) {
			u := get(t)
			host := u[strings.Index(u, "@")+1:]
			if i := strings.Index(u, "//"); !strings.Contains(u, "@") {
				host = u[i+2:]
			}
			host, _, _ = strings.Cut(host, "/")
			c, err := net.DialTimeout("tcp", host, 5*time.Second)
			if err != nil {
				t.Fatalf("%s: %v", u, err)
			}
			_ = c.Close()
		})
	}
}

// The events of a container this test starts and removes: other test
// binaries may start dockertest containers at the same time, so the test
// counts only its own container's events.
func TestContainerEvents(t *testing.T) {
	if os.Getenv(dockertest.EnvDocker) != "1" {
		t.Skip(dockertest.EnvDocker + " not set")
	}
	image := os.Getenv(dockertest.EnvValkeyImage)
	if image == "" {
		image = dockertest.DefaultValkeyImage
	}
	ctx := context.Background()
	since := time.Now()
	c, err := dockertest.Start(ctx, dockertest.ValkeySpec(image))
	if errors.Is(err, dockertest.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	evs, err := dockertest.ContainerEvents(ctx, since, time.Now(), dockertest.Label+"=1")
	if err != nil {
		t.Fatal(err)
	}
	actions := map[string]int{}
	for _, ev := range evs {
		if ev.ID != c.ID {
			continue
		}
		actions[ev.Action]++
		if ev.Attributes[dockertest.Label] != "1" || ev.Time.Before(since.Truncate(time.Second)) {
			t.Errorf("event %+v", ev)
		}
	}
	if actions["create"] != 1 || actions["start"] != 1 || actions["destroy"] != 1 {
		t.Errorf("events of %s: %v, want one create, start and destroy", c.ID, actions)
	}
}

func TestMissingImages(t *testing.T) {
	if os.Getenv(dockertest.EnvDocker) != "1" {
		t.Skip("set " + dockertest.EnvDocker + "=1")
	}
	image := os.Getenv(dockertest.EnvPostgresImage)
	if image == "" {
		image = dockertest.DefaultPostgresImage
	}
	const absent = "pigeon.invalid/dockertest-missing:none"
	missing, err := dockertest.MissingImages(context.Background(), image, absent)
	if errors.Is(err, dockertest.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil || len(missing) != 1 || missing[0] != absent {
		t.Errorf("missing %v, %v; want [%s] (is %s present?)", missing, err, absent, image)
	}
}
