// Command pigeon is Pigeon's single control-plane binary. It runs in the
// all, api or worker role (architecture §3).
package main

import (
	"os"

	"github.com/caredai/pigeon/apps/server/internal/cli"
)

func main() {
	os.Exit(cli.Execute(os.Args[1:], os.Stdout, os.Stderr))
}
