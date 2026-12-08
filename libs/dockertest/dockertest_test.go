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
