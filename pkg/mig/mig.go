/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

// Package mig provides helpers for walking the MIG instances of a PPU device.
package mig

import (
	"fmt"

	"github.com/flytiger-eco/go-hgml/abi"
)

// WalkMigInstances iterates over every MIG instance on device d and invokes f
// with the parent device, the MIG device handle, and the GPU/compute instance
// IDs. Slots reporting not-found or invalid-argument are skipped. d must be
// non-nil.
func WalkMigInstances(d abi.Device, f func(device abi.Device, migDevice abi.Device, giID int, ciID int) error) error {
	count, ret := d.GetMaxMigDeviceCount()
	if ret != abi.OK {
		return fmt.Errorf("error getting max MIG device count: %v", ret)
	}
	for i := uint(0); i < count; i++ {
		migDevice, ret := d.GetMigDeviceHandleByIndex(i)
		if ret == abi.NotFound {
			continue
		}
		if ret == abi.InvalidArgument {
			continue
		}
		if ret != abi.OK {
			return fmt.Errorf("error getting MIG device handle at index '%v': %v", i, ret)
		}
		gID, ret := migDevice.GetGpuInstanceID()
		if ret != abi.OK {
			return fmt.Errorf("failed to get gpu instance id for MIG device: %v", ret)
		}
		cID, ret := migDevice.GetComputeInstanceID()
		if ret != abi.OK {
			return fmt.Errorf("failed to get compute instance id for MIG device: %v", ret)
		}
		// ABI instance IDs are small non-negative integers, so the uint->int
		// narrowing is safe on every supported architecture.
		if err := f(d, migDevice, int(gID), int(cID)); err != nil {
			return fmt.Errorf("error walking migDevice: %w", err)
		}
	}
	return nil
}
