package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/caredai/pigeon/libs/crypto"
)

// newToken is `pigeon token`: Neon storage JWTs signed with Pigeon's key,
// for the storage services' own credentials (storage_controller's
// --jwt-token and --safekeeper-jwt-token, the pageserver's
// control_plane_api_token and NEON_AUTH_TOKEN, the safekeepers'
// --auth-token-path) and for operators. The claims are crypto.StorageClaims,
// the ones `pigeon serve` signs for its storage_controller calls and
// compute specs; the scopes and who accepts them are listed with
// crypto.ScopeTenant.
func newToken(env lookupEnv) *cobra.Command {
	var (
		keyFile  string
		scopes   []string
		tenantID string
		ttl      time.Duration
		outDir   string
	)
	loadSigner := func() (*crypto.Signer, error) {
		data, ok := []byte(nil), false
		if keyFile != "" {
			b, err := os.ReadFile(keyFile)
			if err != nil {
				return nil, fmt.Errorf("signing key: %w", err)
			}
			data, ok = b, true
		} else if v, set := env(EnvPrefix + "SIGNING_KEY"); set {
			data, ok = []byte(v), true
		}
		if !ok {
			return nil, errors.New("signing key (--signing-key-file or PIGEON_SIGNING_KEY) is required")
		}
		s, err := crypto.ParseSignerPEM(data)
		if err != nil {
			return nil, fmt.Errorf("signing key: %w", err)
		}
		return s, nil
	}

	cmd := &cobra.Command{
		Use:   "token",
		Short: "Sign Neon storage JWTs with the signing key",
		Long: `Sign Neon storage JWTs (../neon libs/utils/src/auth.rs Claims) with
Pigeon's Ed25519 signing key, which storage_controller, the pageservers
and the safekeepers verify with the key "pigeon token public-key" prints.

Scopes: tenant (needs --tenant-id), pageserverapi, safekeeperdata,
generations_api, admin, infra, scrubber, controller_peer. The pageserver
accepts tenant and pageserverapi, a safekeeper tenant and safekeeperdata,
and storage_controller each route's own scope or admin.

Without --out-dir the one --scope's token is printed. With --out-dir every
--scope is written to <dir>/<scope>.jwt and the public key to
<dir>/public.pem, readable by all (mode 0644), so services running as
other users can read them; keep the directory private.

The key comes from --signing-key-file (PIGEON_SIGNING_KEY_FILE) or
PIGEON_SIGNING_KEY, as for "pigeon serve".`,
		Example: `  pigeon token --signing-key-file key.pem --scope admin --ttl 1h
  pigeon token --scope tenant --tenant-id 0123456789abcdef0123456789abcdef
  pigeon token --out-dir /auth --scope pageserverapi --scope safekeeperdata`,
		Args: cobra.NoArgs,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			return bindEnv(cmd.Flags(), env)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if len(scopes) == 0 {
				return errors.New("--scope is required")
			}
			if outDir == "" && len(scopes) != 1 {
				return errors.New("one --scope without --out-dir")
			}
			signer, err := loadSigner()
			if err != nil {
				return err
			}
			now := time.Now()
			tokens := make(map[string]string, len(scopes))
			for _, scope := range scopes {
				c, err := crypto.NewStorageClaims(scope, tenantID, now, ttl)
				if err != nil {
					return err
				}
				if tokens[scope], err = signer.Sign(c); err != nil {
					return err
				}
			}
			if outDir == "" {
				_, err := fmt.Fprintln(cmd.OutOrStdout(), tokens[scopes[0]])
				return err
			}
			if err := writeFile(outDir, "public.pem", signer.PublicKeyPEM()); err != nil {
				return err
			}
			for _, scope := range scopes {
				// No trailing newline: the files are read verbatim
				// (storage_controller's env, the pageserver's config).
				if err := writeFile(outDir, scope+".jwt", []byte(tokens[scope])); err != nil {
					return err
				}
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "pigeon token: wrote public.pem and %d token(s) to %s\n", len(scopes), outDir)
			return nil
		},
	}
	pf := cmd.PersistentFlags()
	pf.StringVar(&keyFile, "signing-key-file", "", "Ed25519 signing key, PKCS #8 PEM (or PIGEON_SIGNING_KEY)")
	f := cmd.Flags()
	f.StringSliceVar(&scopes, "scope", nil, "token scope; repeatable with --out-dir")
	f.StringVar(&tenantID, "tenant-id", "", "tenant ID (32 hex digits) of a tenant scope token")
	f.DurationVar(&ttl, "ttl", 0, "token lifetime (0: no exp claim, never expires)")
	f.StringVar(&outDir, "out-dir", "", "write <scope>.jwt and public.pem here instead of printing")

	cmd.AddCommand(&cobra.Command{
		Use:   "public-key",
		Short: "Print the signing key's public key as PEM",
		Long: `Print the signing key's public key as a PKIX "PUBLIC KEY" PEM block: the
value of storage_controller's --public-key (PUBLIC_KEY), and the file
the pageserver's auth_validation_public_key_path and the safekeepers'
--pg-auth-public-key-path and --http-auth-public-key-path name.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			signer, err := loadSigner()
			if err != nil {
				return err
			}
			_, err = cmd.OutOrStdout().Write(signer.PublicKeyPEM())
			return err
		},
	})
	return cmd
}

// writeFile replaces dir/name atomically, so a reader never sees half a
// token.
func writeFile(dir, name string, data []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+name+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}
