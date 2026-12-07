/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

// Package types defines shared constants and data structures used across the
// SAIL PPU device plugin.
package types

import pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"

// PPUDefaultDevicesPaths lists the PPU control device files that are exposed
// to every container using a PPU, in addition to its per-device files.
var (
	PPUDefaultDevicesPaths = []string{
		"/dev/alixpu_ctl",
		"/dev/alixpu",
	}
)

// PPUDeviceInfo describes one advertised device: a whole PPU or a single MIG
// compute instance.
type PPUDeviceInfo struct {
	// PPUDeviceIndex is the hgml index of the parent whole-card PPU.
	PPUDeviceIndex int `json:"ppu_device_index,omitempty"`
	// PPUDeviceUUID is the UUID of the parent whole-card PPU.
	PPUDeviceUUID string `json:"ppu_device_uuid,omitempty"`

	// DeviceUUID is the UUID of the advertised device itself: the MIG
	// instance UUID for MIG entries, or the whole-card UUID otherwise.
	DeviceUUID string `json:"uuid,omitempty"`

	// DevicesMount lists the device files exposed to the container.
	DevicesMount []*pluginapi.DeviceSpec `json:"devices_mount,omitempty"`
	// PathsMount lists additional host paths mounted into the container.
	PathsMount []*pluginapi.Mount `json:"paths_mount,omitempty"`

	// ResourceType is the advertised resource name: PPUDeviceType for a
	// whole card, or the MIG profile name (for example "1u.1g1gb").
	ResourceType string `json:"resource_type,omitempty"`
}
