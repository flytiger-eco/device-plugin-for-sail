/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

// Package cdifile publishes CDI spec files to disk. Specs are validated
// against the CDI version rules and written atomically so readers (containerd)
// never observe a partially written or invalid spec.
package cdifile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	cdispec "tags.cncf.io/container-device-interface/specs-go"
)

// vendorNameRE is the vendor charset this plugin accepts: a domain-like label
// of alphanumerics, dots, dashes and underscores starting with an alphanumeric.
// The vendor is embedded in spec file names (vendor_class.json), so path
// separators or other unexpected characters must be rejected before any file
// is written or removed — a misconfigured RESOURCE_SUFFIX / CDI_VENDOR must
// never escape the CDI directory.
var vendorNameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

// ValidateVendor reports whether vendor is a safe CDI vendor identifier.
func ValidateVendor(vendor string) error {
	if !vendorNameRE.MatchString(vendor) {
		return fmt.Errorf("invalid CDI vendor %q: must start alphanumeric and contain only alphanumerics, dots, dashes or underscores", vendor)
	}
	return nil
}

// writeMu serializes all spec writes within this process. Writers in other
// processes (e.g. a canary plugin sharing /var/run/cdi via RESOURCE_SUFFIX)
// are not covered by this mutex; they rely on unique temp names and the
// atomicity of rename(2) so the published file is always one complete spec.
var writeMu sync.Mutex

// PublishSpec marshals spec, validates it, and atomically publishes it at
// path. Validation runs after marshaling and before any temp file is written.
// A validation failure or a write failure before the rename leaves the
// previously published file (if any) untouched; if the directory fsync after
// the rename fails, the new spec is already published and the error says so.
func PublishSpec(path string, spec *cdispec.Spec) error {
	data, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal CDI spec: %w", err)
	}
	if err := cdispec.ValidateVersion(spec); err != nil {
		return fmt.Errorf("invalid CDI spec for %s: %w", path, err)
	}
	return writeSpecAtomic(path, data)
}

// writeSpecAtomic writes data to path through a unique temp file in the same
// directory: CreateTemp -> Write -> Sync -> Close -> Rename, followed by a
// directory fsync so the rename survives a power loss. The unique temp name
// keeps concurrent writers (in this or other processes) from clobbering each
// other's staging file; rename(2) atomically swaps the published spec.
// Failures before the rename leave the old file untouched; a directory-fsync
// failure after the rename returns an error with the new spec already
// published.
func writeSpecAtomic(path string, data []byte) error {
	writeMu.Lock()
	defer writeMu.Unlock()

	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("failed to create temp file for %s: %w", path, err)
	}
	tmpPath := f.Name()
	// Best-effort cleanup; a no-op once the rename has succeeded.
	defer func() { _ = os.Remove(tmpPath) }()

	if err := writeFileSync(f, data); err != nil {
		_ = f.Close()
		return fmt.Errorf("failed to write CDI spec to %s: %w", tmpPath, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("failed to close temp file %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("failed to publish CDI spec to %s: %w", path, err)
	}
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("CDI spec %s published, but failed to sync directory %s: %w", path, dir, err)
	}
	return nil
}

// writeFileSync sets reader-friendly permissions and flushes the file content
// to disk before the caller closes and renames it.
func writeFileSync(f *os.File, data []byte) error {
	// CreateTemp makes 0600 files; published specs were historically 0644 so
	// non-root tooling can inspect them.
	if err := f.Chmod(0o644); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	return f.Sync()
}

// syncDir fsyncs a directory so a rename inside it is durable across power
// loss (the file content alone being fsynced is not enough).
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}
