/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package imex

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// Regression test (CR-6): production and a canary whose vendor is scoped by
// the resource suffix (cmd scopedCDIVendor) share one CDI directory. The IMEX
// spec filename is vendor-derived, so a canary write must not clobber the
// production spec, and the canary's empty-channel removal (startup with no
// channels, or the label watch disabling IMEX) must only delete its own spec.
func TestGenerateImexCDISpec_CanaryVendorIsolation(t *testing.T) {
	tmp := t.TempDir()
	const prodVendor = "t-head.cn"
	const canaryVendor = prodVendor + "-canary"
	prodPath := filepath.Join(tmp, prodVendor+"_imex-channel.json")
	canaryPath := filepath.Join(tmp, canaryVendor+"_imex-channel.json")

	if err := GenerateImexCDISpec(testChannels(1), prodVendor, tmp); err != nil {
		t.Fatalf("seed production spec: %v", err)
	}
	prodBefore, err := os.ReadFile(prodPath)
	if err != nil {
		t.Fatalf("read production spec: %v", err)
	}

	// The canary publishes its own spec; production must stay byte-identical.
	if err := GenerateImexCDISpec(testChannels(2), canaryVendor, tmp); err != nil {
		t.Fatalf("canary spec: %v", err)
	}
	if _, err := os.Stat(canaryPath); err != nil {
		t.Fatalf("canary spec missing: %v", err)
	}
	prodAfter, err := os.ReadFile(prodPath)
	if err != nil || !bytes.Equal(prodBefore, prodAfter) {
		t.Fatalf("canary write clobbered the production spec (read err=%v)", err)
	}

	// A canary with no channels removes only its own spec.
	if err := GenerateImexCDISpec(nil, canaryVendor, tmp); err != nil {
		t.Fatalf("canary empty-channel removal: %v", err)
	}
	if _, err := os.Stat(canaryPath); !os.IsNotExist(err) {
		t.Fatalf("canary spec should be removed, stat err: %v", err)
	}
	prodAfter, err = os.ReadFile(prodPath)
	if err != nil || !bytes.Equal(prodBefore, prodAfter) {
		t.Fatalf("canary empty-channel removal touched the production spec (read err=%v)", err)
	}
}

// Regression test (F2): an unsafe vendor must be rejected before the IMEX
// empty-channel removal or write touches any file.
func TestGenerateImexCDISpec_UnsafeVendorRejected(t *testing.T) {
	tmp := t.TempDir()
	cdiDir := filepath.Join(tmp, "cdi")
	if err := os.MkdirAll(cdiDir, 0o755); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(tmp, "victim.json")
	if err := os.WriteFile(victim, []byte("sentinel"), 0o644); err != nil {
		t.Fatal(err)
	}
	const badVendor = "t-head.cn/../victim"

	if err := GenerateImexCDISpec(nil, badVendor, cdiDir); err == nil {
		t.Fatal("empty-channel removal with traversal vendor: want error, got nil")
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("sentinel outside CDI dir was deleted: %v", err)
	}
	if err := GenerateImexCDISpec(testChannels(1), badVendor, cdiDir); err == nil {
		t.Fatal("write with traversal vendor: want error, got nil")
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "cdi" && e.Name() != "victim.json" {
			t.Fatalf("unexpected escaped file created: %s", e.Name())
		}
	}
}
