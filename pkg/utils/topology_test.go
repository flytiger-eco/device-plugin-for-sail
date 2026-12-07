/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package utils

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestBuildDeviceNumaTopology(t *testing.T) {
	proc := t.TempDir()
	sys := t.TempDir()
	// Device on NUMA node 0.
	writeFile(t, filepath.Join(proc, "0000:6e:00.0", "information"),
		"Model: \t\t ZW-M890L\nPPU UUID: \t GPU-aaaa\nBus Location: \t 0000:6e:00.0\nDevice Minor: \t 7\n")
	writeFile(t, filepath.Join(sys, "0000:6e:00.0", "numa_node"), "0\n")
	// Device on NUMA node 1.
	writeFile(t, filepath.Join(proc, "0001:03:00.0", "information"),
		"PPU UUID: \t GPU-bbbb\nBus Location: \t 0001:03:00.0\n")
	writeFile(t, filepath.Join(sys, "0001:03:00.0", "numa_node"), "1\n")
	// Missing numa_node file yields -1.
	writeFile(t, filepath.Join(proc, "0000:95:00.0", "information"),
		"PPU UUID: \t GPU-cccc\nBus Location: \t 0000:95:00.0\n")

	topo := buildDeviceNumaTopology(proc, sys)
	if topo["GPU-aaaa"] != 0 {
		t.Fatalf("GPU-aaaa want numa 0, got %d", topo["GPU-aaaa"])
	}
	if topo["GPU-bbbb"] != 1 {
		t.Fatalf("GPU-bbbb want numa 1, got %d", topo["GPU-bbbb"])
	}
	if topo["GPU-cccc"] != -1 {
		t.Fatalf("GPU-cccc (no numa_node) want -1, got %d", topo["GPU-cccc"])
	}
	if len(topo) != 3 {
		t.Fatalf("want 3 entries, got %d (%v)", len(topo), topo)
	}
}

func TestBuildDeviceNumaTopology_MissingProc(t *testing.T) {
	topo := buildDeviceNumaTopology(filepath.Join(t.TempDir(), "nonexistent"), t.TempDir())
	if len(topo) != 0 {
		t.Fatalf("missing proc dir should yield empty topo, got %v", topo)
	}
}

func TestParseInfoField(t *testing.T) {
	info := "Model: \t ZW-M890L\nPPU UUID: \t GPU-11d40318-89d1\nBus Location: \t 0000:6e:00.0\n"
	if got := parseInfoField(info, "PPU UUID"); got != "GPU-11d40318-89d1" {
		t.Fatalf("uuid parse got %q", got)
	}
	if got := parseInfoField(info, "Bus Location"); got != "0000:6e:00.0" {
		t.Fatalf("bus parse got %q", got)
	}
	if got := parseInfoField(info, "Absent"); got != "" {
		t.Fatalf("absent field want empty, got %q", got)
	}
}
