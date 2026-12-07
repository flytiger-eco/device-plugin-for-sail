/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package imex

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/types"
	cdispec "tags.cncf.io/container-device-interface/specs-go"
)

func TestParseChannelIDs(t *testing.T) {
	cases := []struct {
		in   string
		want []int
		err  bool
	}{
		{"", nil, false},
		{"0", []int{0}, false},
		{"0,1", []int{0, 1}, false},
		{" 0 , 1 ", []int{0, 1}, false},
		{"0,,1", []int{0, 1}, false},
		{"a", nil, true},
		{"0,x", nil, true},
	}
	for _, c := range cases {
		got, err := ParseChannelIDs(c.in)
		if c.err {
			if err == nil {
				t.Errorf("ParseChannelIDs(%q): want error, got nil", c.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseChannelIDs(%q): unexpected error: %v", c.in, err)
			continue
		}
		if !equalInts(got, c.want) {
			t.Errorf("ParseChannelIDs(%q): got %v, want %v", c.in, got, c.want)
		}
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestAssertChannelIDsValid mirrors the upstream k8s-device-plugin rules:
// only [] or [0] is valid; everything else is rejected.
func TestAssertChannelIDsValid(t *testing.T) {
	cases := []struct {
		ids  []int
		want bool
	}{
		{nil, true},
		{[]int{}, true},
		{[]int{0}, true},
		{[]int{1}, false},
		{[]int{0, 1}, false},
		{[]int{0, 0}, false},
		{[]int{2}, false},
	}
	for _, c := range cases {
		err := AssertChannelIDsValid(c.ids)
		if c.want && err != nil {
			t.Errorf("AssertChannelIDsValid(%v): want nil, got %v", c.ids, err)
		}
		if !c.want && err == nil {
			t.Errorf("AssertChannelIDsValid(%v): want error, got nil", c.ids)
		}
	}
}

// GetChannels uses the fixed device path /dev/alixpu-caps-imex-channels/channelN,
// which does not exist on non-PPU nodes. This test only covers the "missing"
// branch: required must return an error, non-required must skip.
func TestGetChannels_NotExist(t *testing.T) {
	ch, err := GetChannels([]int{0}, true)
	if err == nil {
		t.Fatalf("GetChannels required on missing device: want error, got nil (channels=%v)", ch)
	}
	if ch != nil {
		t.Fatalf("GetChannels on error: want nil channels, got %v", ch)
	}

	ch, err = GetChannels([]int{0}, false)
	if err != nil {
		t.Fatalf("GetChannels non-required on missing device: want nil error, got %v", err)
	}
	if len(ch) != 0 {
		t.Fatalf("GetChannels non-required on missing device: want empty, got %v", ch)
	}
}

func TestGetChannels_Empty(t *testing.T) {
	ch, err := GetChannels(nil, true)
	if err != nil {
		t.Fatalf("GetChannels(nil): unexpected error: %v", err)
	}
	if ch != nil {
		t.Fatalf("GetChannels(nil): want nil, got %v", ch)
	}
}

func TestCDIQualifiedName(t *testing.T) {
	got := CDIQualifiedName("t-head.cn", "0")
	want := "t-head.cn/imex-channel=0"
	if got != want {
		t.Errorf("CDIQualifiedName = %q, want %q", got, want)
	}
}

func TestGenerateImexCDISpec_Empty(t *testing.T) {
	tmp := t.TempDir()
	filePath := filepath.Join(tmp, "v_imex-channel.json")
	if err := os.WriteFile(filePath, []byte("stale"), 0600); err != nil {
		t.Fatalf("seed stale spec: %v", err)
	}
	if err := GenerateImexCDISpec(nil, "v", tmp); err != nil {
		t.Fatalf("GenerateImexCDISpec(nil): unexpected error: %v", err)
	}
	// With no channels, the stale spec previously written by this plugin must
	// be removed so dynamic mode does not keep exposing the shared channel.
	if _, err := os.Stat(filePath); !os.IsNotExist(err) {
		t.Fatalf("empty channels should remove the spec file, stat err: %v", err)
	}
}

func TestGenerateImexCDISpec_WritesFile(t *testing.T) {
	tmp := t.TempDir()
	channels := Channels{
		{ID: "0", Path: "/dev/alixpu-caps-imex-channels/channel0", HostPath: "/dev/alixpu-caps-imex-channels/channel0"},
		{ID: "1", Path: "/dev/alixpu-caps-imex-channels/channel1", HostPath: "/dev/alixpu-caps-imex-channels/channel1"},
	}
	if err := GenerateImexCDISpec(channels, "t-head.cn", tmp); err != nil {
		t.Fatalf("GenerateImexCDISpec: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(tmp, "t-head.cn_imex-channel.json"))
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
	// rejects spec versions newer than 0.5.0; hostPath device nodes need
	// exactly 0.5.0, so the published spec must stay at 0.5.0.
	if spec.Version != "0.5.0" {
		t.Errorf("Version = %q, want 0.5.0 for containerd 1.7.x compatibility", spec.Version)
	}
	if err := cdispec.ValidateVersion(&spec); err != nil {
		t.Errorf("ValidateVersion(generated spec): %v", err)
	}
	if spec.Kind != "t-head.cn/imex-channel" {
		t.Errorf("Kind = %q, want t-head.cn/imex-channel", spec.Kind)
	}
	if len(spec.Devices) != 2 {
		t.Errorf("devices = %d, want 2", len(spec.Devices))
	}
}

// testChannels builds n synthetic IMEX channels for spec-generation tests.
func testChannels(n int) Channels {
	channels := make(Channels, 0, n)
	for i := 0; i < n; i++ {
		p := fmt.Sprintf("%s/channel%d", ImexChannelDevicePrefix, i)
		channels = append(channels, &Channel{ID: fmt.Sprintf("%d", i), Path: p, HostPath: p})
	}
	return channels
}

// Concurrent spec regeneration (label watch + resync) and reader access must
// never observe a partially written or mixed spec. Regression test for the
// fixed ".tmp" name + non-atomic write corruption (M-1).
func TestGenerateImexCDISpec_ConcurrentWriteRead(t *testing.T) {
	tmp := t.TempDir()
	const vendor = "t-head.cn"
	filePath := filepath.Join(tmp, vendor+"_imex-channel.json")
	if err := GenerateImexCDISpec(testChannels(1), vendor, tmp); err != nil {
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
				n := 1 + (w+i)%3
				if err := GenerateImexCDISpec(testChannels(n), vendor, tmp); err != nil {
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
				if spec.Kind != vendor+"/"+CDIClass || len(spec.Devices) == 0 {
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
