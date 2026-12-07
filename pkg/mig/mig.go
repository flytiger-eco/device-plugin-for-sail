/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

// Package mig provides helpers for walking the MIG instances of a PPU device.
package mig

import (
	"fmt"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/hgml"
)

// WalkMigInstances iterates over every MIG instance on device d and invokes f
// with the parent device, the MIG device handle, and the GPU/compute instance
// IDs. Slots reporting not-found or invalid-argument are skipped.
func WalkMigInstances(d hgml.Device, f func(device hgml.Device, migDevice hgml.Device, giID int, ciID int) error) error {
	count, ret := d.GetMaxMigDeviceCount()
	if ret != hgml.Success {
		return fmt.Errorf("error getting max MIG device count: %v", ret)
	}
	for i := 0; i < count; i++ {
		migDevice, ret := d.GetMigDeviceHandleByIndex(i)
		if ret == hgml.ErrorNotFound {
			continue
		}
		if ret == hgml.ErrorInvalidArgument {
			continue
		}
		if ret != hgml.Success {
			return fmt.Errorf("error getting MIG device handle at index '%v': %v", i, ret)
		}
		gID, ret := migDevice.GetGpuInstanceID()
		if ret != hgml.Success {
			return fmt.Errorf("failed to get gpu instance id for MIG device: %v", ret)
		}
		cID, ret := migDevice.GetComputeInstanceID()
		if ret != hgml.Success {
			return fmt.Errorf("failed to get compute instance id for MIG device: %v", ret)
		}
		if err := f(d, migDevice, gID, cID); err != nil {
			return fmt.Errorf("error walking migDevice: %w", err)
		}
	}
	return nil
}
