package store_test

import (
	"os"
	"testing"

	"github.com/caredai/pigeon/libs/dockertest"
)

// The integration tests share one container per image (libs/dockertest).
func TestMain(m *testing.M) { os.Exit(dockertest.Run(m)) }
