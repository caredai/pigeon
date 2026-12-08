// Package cli defines pigeon's command line.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/caredai/pigeon/apps/server/internal/app"
)

// Version is set at link time with -ldflags "-X …/cli.Version=…".
var Version = "dev"

// Execute runs the command line and returns the process exit code.
func Execute(args []string, stdout, stderr io.Writer) int {
	root := newRoot(stdout, stderr)
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		fmt.Fprintln(stderr, "pigeon:", err)
		return 1
	}
	return 0
}

func newRoot(stdout, stderr io.Writer) *cobra.Command {
	root := &cobra.Command{
		Use:           "pigeon",
		Short:         "Pigeon serverless PostgreSQL control plane",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintln(cmd.OutOrStdout(), Version)
		},
	})
	root.AddCommand(newServe(stderr))
	return root
}

func newServe(stderr io.Writer) *cobra.Command {
	cfg := app.Config{}
	var role string
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the control plane",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			r, err := app.ParseRole(role)
			if err != nil {
				return err
			}
			cfg.Role = r
			cfg.Version = Version
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			log := slog.New(slog.NewJSONHandler(stderr, nil))
			err = app.Run(ctx, cfg, log)
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		},
	}
	cmd.Flags().StringVar(&role, "role", string(app.RoleAll), "process role: all, api or worker")
	cmd.Flags().StringVar(&cfg.HTTPAddr, "http-addr", ":8080", "address of the API and health endpoints")
	return cmd
}
