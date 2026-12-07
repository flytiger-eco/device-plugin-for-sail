/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package utils

import (
	"errors"
	"fmt"
	"testing"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/hgml"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/types"
)

func TestMigDeviceTypeFromName(t *testing.T) {
	cases := []struct {
		name    string
		want    string
		wantErr bool
	}{
		{"MIG 1u.1g1gb", " 1u.1g1gb", false},
		{"MIG 8u.2g4gb", " 8u.2g4gb", false},
		{"  MIG 2u.1g2gb  ", " 2u.1g2gb", false},
		{"MIG", "", true}, // len 3: no spec suffix
		{"MI", "", true},
		{"", "", true},
		{"   ", "", true},
	}
	for _, c := range cases {
		got, err := migDeviceTypeFromName(c.name)
		if c.wantErr {
			if err == nil {
				t.Errorf("migDeviceTypeFromName(%q) expected error, got %q", c.name, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("migDeviceTypeFromName(%q) unexpected error: %v", c.name, err)
			continue
		}
		if got != c.want {
			t.Errorf("migDeviceTypeFromName(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

// fakePPUDevice and fakeMigInstance stand in for the cgo-backed hgml handles
// so the MIG classification logic can be tested without PPU hardware.
type fakePPUDevice struct {
	index    int
	indexRet hgml.Return
	uuid     string
	uuidRet  hgml.Return
	maxMig   int
	maxRet   hgml.Return
}

func (d *fakePPUDevice) GetIndex() (int, hgml.Return)             { return d.index, d.indexRet }
func (d *fakePPUDevice) GetUUID() (string, hgml.Return)           { return d.uuid, d.uuidRet }
func (d *fakePPUDevice) GetMaxMigDeviceCount() (int, hgml.Return) { return d.maxMig, d.maxRet }

type fakeMigInstance struct {
	name    string
	nameRet hgml.Return
	uuid    string
	uuidRet hgml.Return
	gi, ci  int
}

func (m fakeMigInstance) GetName() (string, hgml.Return) { return m.name, m.nameRet }
func (m fakeMigInstance) GetUUID() (string, hgml.Return) { return m.uuid, m.uuidRet }

// fakeMigWalk emulates the production mig.WalkMigInstances contract: a
// non-Success GetMaxMigDeviceCount probe is an error, then f runs for each
// configured instance; walkErr (if set) aborts the walk after those instances.
func fakeMigWalk(instances []fakeMigInstance, walkErr error) migWalker {
	return func(d ppuDevice, f func(migDevice, int, int) error) error {
		count, ret := d.GetMaxMigDeviceCount()
		if ret != hgml.Success {
			return fmt.Errorf("error getting max MIG device count: %v", ret)
		}
		for i := 0; i < count && i < len(instances); i++ {
			if err := f(instances[i], instances[i].gi, instances[i].ci); err != nil {
				return err
			}
		}
		return walkErr
	}
}

func fakeDevicePaths(deviceIndex, gi, ci int) ([]string, error) {
	return []string{
		fmt.Sprintf("/dev/alixpu-caps/gi%d-%d", deviceIndex, gi),
		fmt.Sprintf("/dev/alixpu-caps/ci%d-%d-%d", deviceIndex, gi, ci),
	}, nil
}

func newFakeDevice() *fakePPUDevice {
	return &fakePPUDevice{index: 3, uuid: "PPU-UUID-3"}
}

// CR-2: NotSupported from GetMaxMigDeviceCount means "MIG not present", which
// is normal on non-MIG devices: advertise the whole card without treating it
// as an enumeration failure (the production walker errors on NotSupported, so
// it must not even be invoked).
func TestCollectDeviceInfoMigNotSupported(t *testing.T) {
	dev := newFakeDevice()
	dev.maxRet = hgml.ErrorNotSupported
	walkCalls := 0
	walk := func(d ppuDevice, f func(migDevice, int, int) error) error {
		walkCalls++
		return fakeMigWalk(nil, nil)(d, f)
	}

	infos, err := collectDeviceInfo(dev, walk, fakeDevicePaths)
	if err != nil {
		t.Fatalf("NotSupported must be a normal whole-card outcome, got error: %v", err)
	}
	if walkCalls != 0 {
		t.Fatalf("MIG walk invoked %d times on a non-MIG device, want 0 (spurious error path)", walkCalls)
	}
	if len(infos) != 1 || infos[0].ResourceType != types.PPUDeviceType || infos[0].DeviceUUID != "PPU-UUID-3" {
		t.Fatalf("infos = %#v, want one whole-card entry for PPU-UUID-3", infos)
	}
}

// CR-2: Success with max count 0 also means "MIG not present" -> whole card.
func TestCollectDeviceInfoMigCountZero(t *testing.T) {
	dev := newFakeDevice()
	dev.maxMig, dev.maxRet = 0, hgml.Success

	infos, err := collectDeviceInfo(dev, fakeMigWalk(nil, nil), fakeDevicePaths)
	if err != nil {
		t.Fatalf("max count 0 must be a normal whole-card outcome, got error: %v", err)
	}
	if len(infos) != 1 || infos[0].ResourceType != types.PPUDeviceType {
		t.Fatalf("infos = %#v, want one whole-card entry", infos)
	}
}

// CR-2: a real probe failure (not NotSupported) is an enumeration failure:
// the device must be skipped, never advertised as a whole PPU.
func TestCollectDeviceInfoMigProbeError(t *testing.T) {
	dev := newFakeDevice()
	dev.maxMig, dev.maxRet = 0, hgml.ErrorUnknown

	infos, err := collectDeviceInfo(dev, fakeMigWalk(nil, nil), fakeDevicePaths)
	if err == nil {
		t.Fatalf("probe failure must skip the device, got infos %#v and nil error", infos)
	}
	if len(infos) != 0 {
		t.Fatalf("probe failure must not advertise any entry, got %#v", infos)
	}
}

// CR-2: a walk error before any instance was enumerated must NOT fall back to
// a whole-card advertisement (the original bug).
func TestCollectDeviceInfoMigWalkErrorBeforeInstances(t *testing.T) {
	dev := newFakeDevice()
	dev.maxMig, dev.maxRet = 4, hgml.Success
	walkErr := errors.New("error getting MIG device handle at index '0': 999")

	infos, err := collectDeviceInfo(dev, fakeMigWalk(nil, walkErr), fakeDevicePaths)
	if err == nil {
		t.Fatalf("walk error must skip the device, got infos %#v and nil error", infos)
	}
	if len(infos) != 0 {
		t.Fatalf("walk error must not fall back to whole card, got %#v", infos)
	}
}

// CR-2: a walk error after some instances were enumerated must not commit the
// partial instances nor fall back to a whole card.
func TestCollectDeviceInfoMigWalkErrorMidWalk(t *testing.T) {
	dev := newFakeDevice()
	dev.maxMig, dev.maxRet = 4, hgml.Success
	instances := []fakeMigInstance{{name: "MIG 1u.1g1gb", uuid: "MIG-UUID-1", gi: 0, ci: 0}}
	walkErr := errors.New("error getting MIG device handle at index '1': 999")

	infos, err := collectDeviceInfo(dev, fakeMigWalk(instances, walkErr), fakeDevicePaths)
	if err == nil {
		t.Fatalf("mid-walk error must skip the device, got infos %#v and nil error", infos)
	}
	if len(infos) != 0 {
		t.Fatalf("mid-walk error must not commit partial entries, got %#v", infos)
	}
}

// A MIG-capable card with no instances configured is legitimately a whole PPU.
func TestCollectDeviceInfoMigCapableNoInstances(t *testing.T) {
	dev := newFakeDevice()
	dev.maxMig, dev.maxRet = 4, hgml.Success

	infos, err := collectDeviceInfo(dev, fakeMigWalk(nil, nil), fakeDevicePaths)
	if err != nil {
		t.Fatalf("MIG-capable but unconfigured card: unexpected error: %v", err)
	}
	if len(infos) != 1 || infos[0].ResourceType != types.PPUDeviceType || infos[0].DeviceUUID != "PPU-UUID-3" {
		t.Fatalf("infos = %#v, want one whole-card entry", infos)
	}
}

// Enumerated MIG instances produce one entry per instance with the parent
// card identity and the capability device mounts.
func TestCollectDeviceInfoMigInstances(t *testing.T) {
	dev := newFakeDevice()
	dev.maxMig, dev.maxRet = 4, hgml.Success
	instances := []fakeMigInstance{
		{name: "MIG 1u.1g1gb", uuid: "MIG-UUID-1", gi: 0, ci: 0},
		{name: "MIG 3u.1g3gb", uuid: "MIG-UUID-2", gi: 1, ci: 0},
	}

	infos, err := collectDeviceInfo(dev, fakeMigWalk(instances, nil), fakeDevicePaths)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(infos) != 2 {
		t.Fatalf("infos = %#v, want 2 MIG entries", infos)
	}
	for i, want := range []struct {
		uuid, resourceType string
		gi, ci             int
	}{
		{"MIG-UUID-1", " 1u.1g1gb", 0, 0},
		{"MIG-UUID-2", " 3u.1g3gb", 1, 0},
	} {
		info := infos[i]
		if info.DeviceUUID != want.uuid || info.ResourceType != want.resourceType {
			t.Errorf("entry %d = %q/%q, want %q/%q", i, info.DeviceUUID, info.ResourceType, want.uuid, want.resourceType)
		}
		if info.PPUDeviceIndex != 3 || info.PPUDeviceUUID != "PPU-UUID-3" {
			t.Errorf("entry %d parent = %d/%q, want 3/PPU-UUID-3", i, info.PPUDeviceIndex, info.PPUDeviceUUID)
		}
		caps, _ := fakeDevicePaths(3, want.gi, want.ci)
		wantMounts := append([]string{"/dev/alixpu_ppu3"}, caps...)
		if len(info.DevicesMount) != len(wantMounts) {
			t.Fatalf("entry %d mounts = %#v, want %v", i, info.DevicesMount, wantMounts)
		}
		for j, m := range info.DevicesMount {
			if m.ContainerPath != wantMounts[j] || m.HostPath != wantMounts[j] {
				t.Errorf("entry %d mount %d = %q, want %q", i, j, m.ContainerPath, wantMounts[j])
			}
		}
	}
}

// Identity probe failures skip the device with an error.
func TestCollectDeviceInfoIdentityErrors(t *testing.T) {
	badIndex := newFakeDevice()
	badIndex.indexRet = hgml.ErrorUnknown
	if infos, err := collectDeviceInfo(badIndex, fakeMigWalk(nil, nil), fakeDevicePaths); err == nil || len(infos) != 0 {
		t.Fatalf("GetIndex failure: want error and no entries, got %#v / %v", infos, err)
	}
	badUUID := newFakeDevice()
	badUUID.uuidRet = hgml.ErrorUnknown
	if infos, err := collectDeviceInfo(badUUID, fakeMigWalk(nil, nil), fakeDevicePaths); err == nil || len(infos) != 0 {
		t.Fatalf("GetUUID failure: want error and no entries, got %#v / %v", infos, err)
	}
}
