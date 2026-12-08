/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package mig

import (
	"errors"
	"slices"
	"testing"

	"github.com/flytiger-eco/go-hgml/abi"
	"github.com/flytiger-eco/go-hgml/hgmtest"
)

// migInstance returns a MIG device double reporting the given instance IDs.
func migInstance(gi, ci uint) *hgmtest.Device {
	d := hgmtest.NewDevice()
	d.GetGpuInstanceIDFunc = func() (uint, abi.Status) { return gi, abi.OK }
	d.GetComputeInstanceIDFunc = func() (uint, abi.Status) { return ci, abi.OK }
	return d
}

func TestWalkMigInstancesSuccess(t *testing.T) {
	d := hgmtest.NewDevice()
	d.GetMaxMigDeviceCountFunc = func() (uint, abi.Status) { return 2, abi.OK }
	d.GetMigDeviceHandleByIndexFunc = func(i uint) (abi.Device, abi.Status) {
		return migInstance(i, i+1), abi.OK
	}
	var got []int
	err := WalkMigInstances(d, func(_, _ abi.Device, gi, ci int) error {
		got = append(got, gi, ci)
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := []int{0, 1, 1, 2}; !slices.Equal(got, want) {
		t.Errorf("instance IDs = %v, want %v", got, want)
	}
}

func TestWalkMigInstancesCountError(t *testing.T) {
	d := hgmtest.NewDevice()
	d.GetMaxMigDeviceCountFunc = func() (uint, abi.Status) { return 0, abi.DeviceLost }
	err := WalkMigInstances(d, func(_, _ abi.Device, _, _ int) error { return nil })
	if err == nil {
		t.Fatal("count probe failure must abort the walk")
	}
}

func TestWalkMigInstancesSkipsAbsentSlots(t *testing.T) {
	for _, skip := range []abi.Status{abi.NotFound, abi.InvalidArgument} {
		t.Run(skip.String(), func(t *testing.T) {
			d := hgmtest.NewDevice()
			d.GetMaxMigDeviceCountFunc = func() (uint, abi.Status) { return 3, abi.OK }
			d.GetMigDeviceHandleByIndexFunc = func(i uint) (abi.Device, abi.Status) {
				if i == 1 {
					return nil, skip
				}
				return migInstance(i, 0), abi.OK
			}
			var count int
			err := WalkMigInstances(d, func(_, _ abi.Device, _, _ int) error { count++; return nil })
			if err != nil {
				t.Fatalf("absent slot must be skipped, got error: %v", err)
			}
			if count != 2 {
				t.Errorf("visited %d instances, want 2 (slot 1 skipped)", count)
			}
		})
	}
}

func TestWalkMigInstancesHandleError(t *testing.T) {
	d := hgmtest.NewDevice()
	d.GetMaxMigDeviceCountFunc = func() (uint, abi.Status) { return 1, abi.OK }
	d.GetMigDeviceHandleByIndexFunc = func(uint) (abi.Device, abi.Status) { return nil, abi.DeviceLost }
	err := WalkMigInstances(d, func(_, _ abi.Device, _, _ int) error { return nil })
	if err == nil {
		t.Fatal("a non-skippable handle error must abort the walk")
	}
}

func TestWalkMigInstancesInstanceIDErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*hgmtest.Device)
	}{
		{"gpu instance id", func(m *hgmtest.Device) {
			m.GetGpuInstanceIDFunc = func() (uint, abi.Status) { return 0, abi.DeviceLost }
		}},
		{"compute instance id", func(m *hgmtest.Device) {
			m.GetComputeInstanceIDFunc = func() (uint, abi.Status) { return 0, abi.DeviceLost }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := migInstance(0, 0)
			tc.set(m)
			d := hgmtest.NewDevice()
			d.GetMaxMigDeviceCountFunc = func() (uint, abi.Status) { return 1, abi.OK }
			d.GetMigDeviceHandleByIndexFunc = func(uint) (abi.Device, abi.Status) { return m, abi.OK }
			err := WalkMigInstances(d, func(_, _ abi.Device, _, _ int) error { return nil })
			if err == nil {
				t.Fatalf("%s failure must abort the walk", tc.name)
			}
		})
	}
}

func TestWalkMigInstancesCallbackError(t *testing.T) {
	d := hgmtest.NewDevice()
	d.GetMaxMigDeviceCountFunc = func() (uint, abi.Status) { return 2, abi.OK }
	d.GetMigDeviceHandleByIndexFunc = func(i uint) (abi.Device, abi.Status) { return migInstance(i, 0), abi.OK }
	cbErr := errors.New("callback failed")
	var count int
	err := WalkMigInstances(d, func(_, _ abi.Device, _, _ int) error {
		count++
		return cbErr
	})
	if !errors.Is(err, cbErr) {
		t.Fatalf("callback error must propagate wrapped, got %v", err)
	}
	if count != 1 {
		t.Errorf("walk continued after callback error: visited %d, want 1", count)
	}
}
