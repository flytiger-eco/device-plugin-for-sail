/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package cdi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/cdifile"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/imex"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/types"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
	cdispec "tags.cncf.io/container-device-interface/specs-go"
)

func TestQualifiedName(t *testing.T) {
	got := QualifiedName("t-head.cn", "ppu", "uuid-123")
	want := "t-head.cn/ppu=uuid-123"
	if got != want {
		t.Errorf("QualifiedName = %q, want %q", got, want)
	}
}

func TestGeneratePPUCDISpec_Empty(t *testing.T) {
	tmp := t.TempDir()
	if err := GeneratePPUCDISpec("v", tmp, nil); err != nil {
		t.Fatalf("GeneratePPUCDISpec(nil): %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "v_ppu.json")); !os.IsNotExist(err) {
		t.Fatalf("empty devices should not write a spec file, stat err: %v", err)
	}
}

func TestGeneratePPUCDISpec_WritesFile(t *testing.T) {
	tmp := t.TempDir()
	devices := map[string]*types.PPUDeviceInfo{
		"uuid-1": {
			DeviceUUID: "uuid-1",
			DevicesMount: []*pluginapi.DeviceSpec{
				{ContainerPath: "/dev/alixpu_ppu0", HostPath: "/dev/alixpu_ppu0", Permissions: "rmw"},
			},
		},
		"uuid-2": {
			DeviceUUID: "uuid-2",
			DevicesMount: []*pluginapi.DeviceSpec{
				{ContainerPath: "/dev/alixpu_ppu1", HostPath: "/dev/alixpu_ppu1", Permissions: "rmw"},
			},
		},
	}
	if err := GeneratePPUCDISpec("t-head.cn", tmp, devices); err != nil {
		t.Fatalf("GeneratePPUCDISpec: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(tmp, "t-head.cn_ppu.json"))
	if err != nil {
		t.Fatalf("spec file not written: %v", err)
	}

	// The serialized version key is "cdiVersion" (not "version"); assert the
	// raw key explicitly so a wrong tag cannot silently pass as a dead field.
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal raw spec: %v", err)
	}
	if _, ok := raw["cdiVersion"]; !ok {
		t.Fatalf("spec JSON is missing the cdiVersion key: %s", data)
	}

	var spec cdispec.Spec
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatalf("unmarshal spec: %v", err)
	}
	if spec.Version != types.CDIVersion {
		t.Errorf("Version = %q, want types.CDIVersion %q", spec.Version, types.CDIVersion)
	}
	// Compatibility pin: containerd 1.7.0-1.7.11 bundles CDI v0.5.4, which
	// rejects spec versions newer than 0.5.0. Every feature used here
	// (hostPath device nodes) is available at 0.5.0, so the published spec
	// must stay at 0.5.0 to cover all containerd 1.7.x releases.
	if spec.Version != "0.5.0" {
		t.Errorf("Version = %q, want 0.5.0 for containerd 1.7.x compatibility", spec.Version)
	}
	if err := cdispec.ValidateVersion(&spec); err != nil {
		t.Errorf("ValidateVersion(generated spec): %v", err)
	}
	if spec.Kind != "t-head.cn/ppu" {
		t.Errorf("Kind = %q, want t-head.cn/ppu", spec.Kind)
	}
	if len(spec.Devices) != 2 {
		t.Errorf("devices = %d, want 2", len(spec.Devices))
	}
	// The default device nodes (/dev/alixpu_ctl, /dev/alixpu) must appear in the
	// spec-level ContainerEdits.
	if len(spec.ContainerEdits.DeviceNodes) != len(types.PPUDefaultDevicesPaths) {
		t.Errorf("default device nodes = %d, want %d", len(spec.ContainerEdits.DeviceNodes), len(types.PPUDefaultDevicesPaths))
	}
}

func TestBuildCDIAllocateResponse(t *testing.T) {
	resp := &pluginapi.ContainerAllocateResponse{}
	channels := imex.Channels{
		{ID: "0", Path: "/dev/alixpu-caps-imex-channels/channel0", HostPath: "/dev/alixpu-caps-imex-channels/channel0"},
	}
	BuildCDIAllocateResponse("t-head.cn", []string{"uuid-1"}, channels, resp)

	// Expect 1 PPU CDI device plus 1 IMEX CDI device.
	if len(resp.CdiDevices) != 2 {
		t.Fatalf("CdiDevices = %d, want 2", len(resp.CdiDevices))
	}
	wantPPU := "t-head.cn/ppu=uuid-1"
	wantIMEX := "t-head.cn/imex-channel=0"
	got := map[string]bool{}
	for _, d := range resp.CdiDevices {
		got[d.Name] = true
	}
	if !got[wantPPU] {
		t.Errorf("missing PPU CDI device %q in %v", wantPPU, got)
	}
	if !got[wantIMEX] {
		t.Errorf("missing IMEX CDI device %q in %v", wantIMEX, got)
	}
}

func TestBuildCDIAllocateResponse_NoIMEX(t *testing.T) {
	resp := &pluginapi.ContainerAllocateResponse{}
	BuildCDIAllocateResponse("v", []string{"uuid-1"}, nil, resp)
	if len(resp.CdiDevices) != 1 {
		t.Fatalf("CdiDevices = %d, want 1 (PPU only)", len(resp.CdiDevices))
	}
	if resp.CdiDevices[0].Name != "v/ppu=uuid-1" {
		t.Errorf("CdiDevices[0] = %q, want v/ppu=uuid-1", resp.CdiDevices[0].Name)
	}
	if len(resp.Envs) != 0 {
		t.Errorf("no environment variable should be injected, got %v", resp.Envs)
	}
}

// testDevices builds n synthetic PPU devices for spec-generation tests.
func testDevices(n int) map[string]*types.PPUDeviceInfo {
	devices := make(map[string]*types.PPUDeviceInfo, n)
	for i := 0; i < n; i++ {
		uuid := fmt.Sprintf("uuid-%d", i)
		devPath := fmt.Sprintf("/dev/alixpu_ppu%d", i)
		devices[uuid] = &types.PPUDeviceInfo{
			DeviceUUID: uuid,
			DevicesMount: []*pluginapi.DeviceSpec{
				{ContainerPath: devPath, HostPath: devPath, Permissions: "rmw"},
			},
		}
	}
	return devices
}

// A previous run may have published a spec; discovering zero devices must
// remove it so containerd cannot keep resolving stale device names.
func TestGeneratePPUCDISpec_EmptyRemovesStaleSpec(t *testing.T) {
	tmp := t.TempDir()
	if err := GeneratePPUCDISpec("v", tmp, testDevices(1)); err != nil {
		t.Fatalf("seed spec: %v", err)
	}
	filePath := filepath.Join(tmp, "v_ppu.json")
	if _, err := os.Stat(filePath); err != nil {
		t.Fatalf("seed spec missing: %v", err)
	}
	if err := GeneratePPUCDISpec("v", tmp, nil); err != nil {
		t.Fatalf("GeneratePPUCDISpec(nil): %v", err)
	}
	if _, err := os.Stat(filePath); !os.IsNotExist(err) {
		t.Fatalf("empty devices must remove the stale spec, stat err: %v", err)
	}
}

// GeneratePPUCDISpec publishes through cdifile.PublishSpec; a spec that fails
// CDI version validation must never replace the previously published file.
func TestGeneratePPUCDISpec_InvalidSpecKeepsOldFile(t *testing.T) {
	tmp := t.TempDir()
	if err := GeneratePPUCDISpec("v", tmp, testDevices(1)); err != nil {
		t.Fatalf("seed spec: %v", err)
	}
	filePath := filepath.Join(tmp, "v_ppu.json")
	oldData, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("read seed spec: %v", err)
	}

	// hostPath device nodes require CDI >= 0.5.0, so a 0.4.0 spec carrying
	// them is invalid and must be rejected before publication.
	bad := &cdispec.Spec{
		Version: "0.4.0",
		Kind:    "v/" + PPUClass,
		Devices: []cdispec.Device{
			{
				Name: "uuid-0",
				ContainerEdits: cdispec.ContainerEdits{
					DeviceNodes: []*cdispec.DeviceNode{
						{Path: "/dev/alixpu_ppu0", HostPath: "/dev/alixpu_ppu0"},
					},
				},
			},
		},
	}
	if err := cdifile.PublishSpec(filePath, bad); err == nil {
		t.Fatal("PublishSpec(invalid spec): want validation error, got nil")
	}
	newData, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("read spec after failed publish: %v", err)
	}
	if !bytes.Equal(oldData, newData) {
		t.Fatalf("invalid spec must keep the old file:\nold=%s\nnew=%s", oldData, newData)
	}
}

// Multiple writers (e.g. a canary plugin sharing /var/run/cdi) plus concurrent
// readers must never observe a partially written or mixed spec. Regression
// test for the fixed ".tmp" name + non-atomic write corruption (M-1).
func TestGeneratePPUCDISpec_ConcurrentWriteRead(t *testing.T) {
	tmp := t.TempDir()
	const vendor = "t-head.cn"
	filePath := filepath.Join(tmp, vendor+"_ppu.json")
	if err := GeneratePPUCDISpec(vendor, tmp, testDevices(1)); err != nil {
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
				n := 1 + (w+i)%4
				if err := GeneratePPUCDISpec(vendor, tmp, testDevices(n)); err != nil {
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
				var spec cdispec.Spec
				if err := json.Unmarshal(data, &spec); err != nil {
					record(fmt.Sprintf("illegal JSON published: %v", err))
					continue
				}
				if spec.Kind != vendor+"/"+PPUClass || len(spec.Devices) == 0 {
					record(fmt.Sprintf("unexpected spec content: kind=%q devices=%d", spec.Kind, len(spec.Devices)))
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
	// No staging files may survive publication.
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(filePath) {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("unexpected files left in CDI dir: %v", names)
	}
}

// Regression test (CR-6): production and a canary whose vendor is scoped by
// the resource suffix (cmd scopedCDIVendor) share one CDI directory. Each
// vendor must own a distinct spec file: a canary write must not clobber the
// production spec, and the canary's empty-set removal must only delete its
// own spec, never the production one.
func TestGeneratePPUCDISpec_CanaryVendorIsolation(t *testing.T) {
	tmp := t.TempDir()
	const prodVendor = "t-head.cn"
	const canaryVendor = prodVendor + "-canary"
	prodPath := filepath.Join(tmp, prodVendor+"_ppu.json")
	canaryPath := filepath.Join(tmp, canaryVendor+"_ppu.json")

	if err := GeneratePPUCDISpec(prodVendor, tmp, testDevices(2)); err != nil {
		t.Fatalf("seed production spec: %v", err)
	}
	prodBefore, err := os.ReadFile(prodPath)
	if err != nil {
		t.Fatalf("read production spec: %v", err)
	}

	// The canary publishes its own spec; production must stay byte-identical.
	if err := GeneratePPUCDISpec(canaryVendor, tmp, testDevices(1)); err != nil {
		t.Fatalf("canary spec: %v", err)
	}
	canaryData, err := os.ReadFile(canaryPath)
	if err != nil {
		t.Fatalf("canary spec missing: %v", err)
	}
	var canarySpec cdispec.Spec
	if err := json.Unmarshal(canaryData, &canarySpec); err != nil {
		t.Fatalf("unmarshal canary spec: %v", err)
	}
	if canarySpec.Kind != canaryVendor+"/"+PPUClass {
		t.Fatalf("canary Kind = %q, want %q (qualified names must be isolated too)",
			canarySpec.Kind, canaryVendor+"/"+PPUClass)
	}
	prodAfter, err := os.ReadFile(prodPath)
	if err != nil || !bytes.Equal(prodBefore, prodAfter) {
		t.Fatalf("canary write clobbered the production spec (read err=%v)", err)
	}

	// A canary discovering zero devices removes only its own spec.
	if err := GeneratePPUCDISpec(canaryVendor, tmp, nil); err != nil {
		t.Fatalf("canary empty-set removal: %v", err)
	}
	if _, err := os.Stat(canaryPath); !os.IsNotExist(err) {
		t.Fatalf("canary spec should be removed, stat err: %v", err)
	}
	prodAfter, err = os.ReadFile(prodPath)
	if err != nil || !bytes.Equal(prodBefore, prodAfter) {
		t.Fatalf("canary empty-set removal touched the production spec (read err=%v)", err)
	}
}

// Regression test (F2): an unsafe vendor (e.g. a RESOURCE_SUFFIX containing
// path separators) must be rejected before any file operation: the empty-set
// removal must not delete files outside the CDI directory, and the write path
// must not create escaped files either.
func TestGeneratePPUCDISpec_UnsafeVendorRejected(t *testing.T) {
	tmp := t.TempDir()
	cdiDir := filepath.Join(tmp, "cdi")
	if err := os.MkdirAll(cdiDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Sentinel outside the CDI directory that a traversal vendor would hit.
	victim := filepath.Join(tmp, "victim.json")
	if err := os.WriteFile(victim, []byte("sentinel"), 0o644); err != nil {
		t.Fatal(err)
	}
	const badVendor = "t-head.cn/../victim"

	// Empty device set: removal path must error and leave the sentinel.
	if err := GeneratePPUCDISpec(badVendor, cdiDir, nil); err == nil {
		t.Fatal("empty-set removal with traversal vendor: want error, got nil")
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("sentinel outside CDI dir was deleted: %v", err)
	}

	// Non-empty device set: write path must error and create no escaped file.
	devices := map[string]*types.PPUDeviceInfo{
		"GPU-test": {DeviceUUID: "GPU-test", DevicesMount: []*pluginapi.DeviceSpec{
			{HostPath: "/dev/alixpu_ppu0", ContainerPath: "/dev/alixpu_ppu0", Permissions: "rmw"},
		}},
	}
	if err := GeneratePPUCDISpec(badVendor, cdiDir, devices); err == nil {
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
