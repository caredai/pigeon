package computespec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
)

// RemoteExtSpec is compute_api::spec::RemoteExtSpec (../neon
// libs/compute_api/src/spec.rs, checked at neon 88a82645b on 2026-12-08):
// the extensions a compute may download on demand. compute_ctl writes the
// control files from ExtensionData at start, so CREATE EXTENSION sees the
// extension; when PostgreSQL then needs its files (or a library from
// LibraryIndex is loaded), the neon extension asks compute_ctl, which
// fetches <base>/<BUILD_TAG>/<arch>/v<PG>/extensions/<ext>.tar.zst from
// compute_ctl --remote-ext-base-url (compute_tools/src/extension_server.rs).
// BUILD_TAG is compiled into compute_ctl, so the bundles must come from the
// same build as the compute image (pigeon images/extension-repo).
//
// The published ext_index.json of a build is this structure.
type RemoteExtSpec struct {
	PublicExtensions []string                 `json:"public_extensions,omitempty"`
	CustomExtensions []string                 `json:"custom_extensions,omitempty"`
	LibraryIndex     map[string]string        `json:"library_index"`
	ExtensionData    map[string]ExtensionData `json:"extension_data"`
}

// ExtensionData is compute_api::spec::ExtensionData.
type ExtensionData struct {
	// ControlData maps control file names to their contents.
	ControlData map[string]string `json:"control_data"`
	ArchivePath string            `json:"archive_path"`
}

// Validate checks that every extension offered has its data and that the
// library index points at known extensions.
func (r *RemoteExtSpec) Validate() error {
	if len(r.PublicExtensions) == 0 && len(r.CustomExtensions) == 0 {
		return errors.New("remote extensions: no public or custom extensions")
	}
	for _, e := range slices.Concat(r.PublicExtensions, r.CustomExtensions) {
		d, ok := r.ExtensionData[e]
		if !ok {
			return fmt.Errorf("remote extensions: %q has no extension_data", e)
		}
		if len(d.ControlData) == 0 {
			return fmt.Errorf("remote extensions: %q has no control file", e)
		}
	}
	for lib, e := range r.LibraryIndex {
		if _, ok := r.ExtensionData[e]; !ok {
			return fmt.Errorf("remote extensions: library %q maps to unknown extension %q", lib, e)
		}
	}
	return nil
}

// Names returns the extensions a compute may install, sorted.
func (r *RemoteExtSpec) Names() []string {
	names := slices.Concat(r.PublicExtensions, r.CustomExtensions)
	slices.Sort(names)
	return slices.Compact(names)
}

// maxIndexSize bounds a fetched ext_index.json.
const maxIndexSize = 16 << 20

// FetchRemoteExtSpec reads and validates a published ext_index.json.
func FetchRemoteExtSpec(ctx context.Context, hc *http.Client, url string) (*RemoteExtSpec, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("remote extensions: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("remote extensions: GET %s: %s", url, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxIndexSize+1))
	if err != nil {
		return nil, fmt.Errorf("remote extensions: %w", err)
	}
	if len(body) > maxIndexSize {
		return nil, fmt.Errorf("remote extensions: %s is larger than %d bytes", url, maxIndexSize)
	}
	var r RemoteExtSpec
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("remote extensions: %s: %w", url, err)
	}
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return &r, nil
}
