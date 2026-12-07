/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package types

const (
	// PPUDeviceType is the resource type advertised for whole-card PPUs.
	PPUDeviceType = "ppu"
	// DevicePluginName is the plugin (and root command) name.
	DevicePluginName = "device-plugin-for-sail"

	// ResourcePrefix is the Kubernetes extended-resource prefix under which
	// PPU resources are advertised, under the t-head.cn brand.
	ResourcePrefix = "t-head.cn"

	// DevicePermission is the cgroup permission (read, mknod, write) used
	// when mounting PPU device files into containers.
	DevicePermission = "rmw"
	// PPUDevicePathPrefix is the device-file path prefix; the device index
	// is appended to form the per-device path.
	PPUDevicePathPrefix = "/dev/alixpu_ppu"

	// DicPath is the driver directory exposing per-device MIG capabilities.
	DicPath = "/proc/driver/alixpu/capabilities"
	// MIGDir is the subdirectory holding MIG instance entries.
	MIGDir = "mig"
	// DeviceFileMinorKey is the key whose value in an access file holds the
	// capability device file minor number.
	DeviceFileMinorKey = "DeviceFileMinor"
	// AccessFile is the per-instance capability file describing its device
	// file minor.
	AccessFile = "access"

	// PPUGiFilePrefix is the directory-name prefix for GPU instances.
	PPUGiFilePrefix = "gi"
	// PPUCiFilePrefix is the directory-name prefix for compute instances.
	PPUCiFilePrefix = "ci"

	// PPUDeviceCapsDirectory is the directory holding capability device files.
	PPUDeviceCapsDirectory = "/dev/alixpu-caps"
	// PPUDeviceCapFile is the capability device-file name prefix; the minor
	// number is appended to form the file name.
	PPUDeviceCapFile = "alixpu-cap"

	// CDIVersion is the CDI specification version written into spec files.
	// Pinned to 0.5.0: hostPath device nodes require >= 0.5.0, while
	// containerd 1.7.0-1.7.11 bundles CDI v0.5.4, which rejects spec versions
	// newer than 0.5.0. 0.5.0 covers every feature used here and every
	// containerd 1.7.x release.
	CDIVersion = "0.5.0"
)
