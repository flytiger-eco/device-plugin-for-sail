/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package cdifile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	cdispec "tags.cncf.io/container-device-interface/specs-go"
)

// testSpec builds a minimal 0.5.0 spec using hostPath device nodes, the same
// feature set the PPU and IMEX generators publish.
func testSpec() *cdispec.Spec {
	return &cdispec.Spec{
		Version: "0.5.0",
		Kind:    "t-head.cn/ppu",
		Devices: []cdispec.Device{
			{
				Name: "0",
				ContainerEdits: cdispec.ContainerEdits{
					DeviceNodes: []*cdispec.DeviceNode{
						{Path: "/dev/alixpu_ppu0", HostPath: "/dev/alixpu_ppu0"},
					},
				},
			},
		},
	}
}

func TestPublishSpec_Valid(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "t-head.cn_ppu.json")
	if err := PublishSpec(filePath, testSpec()); err != nil {
		t.Fatalf("PublishSpec: %v", err)
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("read published spec: %v", err)
	}
	var spec cdispec.Spec
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatalf("unmarshal published spec: %v", err)
	}
	if spec.Version != "0.5.0" || spec.Kind != "t-head.cn/ppu" || len(spec.Devices) != 1 {
		t.Errorf("unexpected published spec: version=%q kind=%q devices=%d", spec.Version, spec.Kind, len(spec.Devices))
	}
	if err := cdispec.ValidateVersion(&spec); err != nil {
		t.Errorf("ValidateVersion(published spec): %v", err)
	}
	fi, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("stat published spec: %v", err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("published spec mode = %v, want 0644", fi.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("staging files left behind: %v", entries)
	}
}

// A spec with an unknown version must be rejected and must not replace the
// previously published file.
func TestPublishSpec_InvalidVersionKeepsOldFile(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "spec.json")
	if err := os.WriteFile(filePath, []byte("previous-spec"), 0o644); err != nil {
		t.Fatalf("seed old spec: %v", err)
	}
	spec := testSpec()
	spec.Version = "9.9.9"
	if err := PublishSpec(filePath, spec); err == nil {
		t.Fatal("PublishSpec(invalid version): want error, got nil")
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("read spec after failed publish: %v", err)
	}
	if string(data) != "previous-spec" {
		t.Fatalf("invalid spec must keep the old file, got %q", data)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("staging files left behind: %v", entries)
	}
}

// hostPath device nodes require CDI >= 0.5.0: a 0.4.0 spec carrying them is
// invalid even though 0.4.0 is a known version, and must not be published.
func TestPublishSpec_FeatureVersionMismatchKeepsOldFile(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "spec.json")
	if err := os.WriteFile(filePath, []byte("previous-spec"), 0o644); err != nil {
		t.Fatalf("seed old spec: %v", err)
	}
	spec := testSpec()
	spec.Version = "0.4.0"
	err := PublishSpec(filePath, spec)
	if err == nil {
		t.Fatal("PublishSpec(0.4.0 + hostPath): want error, got nil")
	}
	if !strings.Contains(err.Error(), "0.5.0") {
		t.Errorf("error should mention the minimum required version 0.5.0: %v", err)
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("read spec after failed publish: %v", err)
	}
	if string(data) != "previous-spec" {
		t.Fatalf("invalid spec must keep the old file, got %q", data)
	}
}

// Concurrent writers and readers must always observe one complete document,
// never a truncated or mixed write (M-1 regression at the helper level).
func TestWriteSpecAtomic_ConcurrentWritersReaders(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "spec.json")
	payload := strings.Repeat("x", 256)
	doc := func(seq int) []byte {
		return []byte(fmt.Sprintf(`{"cdiVersion":"0.5.0","seq":%d,"payload":%q}`, seq, payload))
	}
	if err := writeSpecAtomic(filePath, doc(0)); err != nil {
		t.Fatalf("seed spec: %v", err)
	}

	var failures atomic.Int64
	var errMu sync.Mutex
	var firstErr string
	record := func(msg string) {
		failures.Add(1)
		errMu.Lock()
		defer errMu.Unlock()
		if firstErr == "" {
			firstErr = msg
		}
	}

	const writers, iterations, readers = 8, 80, 3
	done := make(chan struct{})
	var writersWG, readersWG sync.WaitGroup
	for w := 0; w < writers; w++ {
		writersWG.Add(1)
		go func(w int) {
			defer writersWG.Done()
			for i := 0; i < iterations; i++ {
				if err := writeSpecAtomic(filePath, doc(w*iterations+i)); err != nil {
					record(fmt.Sprintf("writer %d iter %d: %v", w, i, err))
				}
			}
		}(w)
	}
	for r := 0; r < readers; r++ {
		readersWG.Add(1)
		go func() {
			defer readersWG.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				data, err := os.ReadFile(filePath)
				if err != nil {
					record(fmt.Sprintf("read: %v", err))
					continue
				}
				var parsed struct {
					CDIVersion string `json:"cdiVersion"`
					Seq        int    `json:"seq"`
					Payload    string `json:"payload"`
				}
				if err := json.Unmarshal(data, &parsed); err != nil {
					record(fmt.Sprintf("illegal JSON published: %v", err))
					continue
				}
				if parsed.CDIVersion != "0.5.0" || parsed.Payload != payload {
					record(fmt.Sprintf("mixed document published: version=%q payloadLen=%d", parsed.CDIVersion, len(parsed.Payload)))
				}
			}
		}()
	}
	writersWG.Wait()
	close(done)
	readersWG.Wait()

	if failures.Load() != 0 {
		t.Fatalf("%d concurrent write/read failures, first: %s", failures.Load(), firstErr)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("staging files left behind: %v", entries)
	}
}

// A failed rename (target is a directory) must return an error and clean up
// the staging file.
func TestWriteSpecAtomic_RenameFailureCleansTemp(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	if err := writeSpecAtomic(target, []byte("{}")); err == nil {
		t.Fatal("writeSpecAtomic onto a directory: want error, got nil")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "target" {
		t.Fatalf("temp file not cleaned up: %v", entries)
	}
}

// A missing parent directory must fail cleanly (no staging file is created).
func TestWriteSpecAtomic_MissingDir(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "missing", "spec.json")
	if err := writeSpecAtomic(filePath, []byte("{}")); err == nil {
		t.Fatal("writeSpecAtomic into a missing directory: want error, got nil")
	}
}

// Regression test (F2): the vendor is embedded in spec file names, so unsafe
// characters (path separators above all) must be rejected before any file is
// written or removed.
func TestValidateVendor(t *testing.T) {
	valid := []string{
		"t-head.cn",
		"t-head.cn-canary",
		"vendor_1.test-2",
		"a",
		"0vendor",
	}
	for _, v := range valid {
		if err := ValidateVendor(v); err != nil {
			t.Errorf("ValidateVendor(%q) = %v, want nil", v, err)
		}
	}
	invalid := []string{
		"",
		"t-head.cn/../../../../victim",
		"a/b",
		`a\b`,
		"../x",
		".leading-dot",
		"-leading-dash",
		"a b",
		"!bad",
		"vendor$",
		"t-head.cn-canary/extra",
	}
	for _, v := range invalid {
		if err := ValidateVendor(v); err == nil {
			t.Errorf("ValidateVendor(%q) = nil, want error", v)
		}
	}
}
