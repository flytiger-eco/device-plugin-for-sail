/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package utils

import (
	"fmt"
	"strings"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/hgml"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/mig"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/types"
	log "k8s.io/klog/v2"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

// BuildPPUDeviceInfo builds device information for all PPUs on this node,
// grouped by resource type. Devices are enumerated through hgml: a device with
// MIG instances contributes one entry per compute instance under its MIG
// device type, a device without MIG support or without configured instances is
// reported as a whole PPU, and a device whose MIG enumeration fails is skipped
// (with an error log) rather than misadvertised as a whole PPU.
func BuildPPUDeviceInfo() (map[string][]*types.PPUDeviceInfo, error) {
	ret := hgml.Init()
	if ret != hgml.Success {
		return nil, fmt.Errorf("failed to initialize HGML: %v (%s)", ret, hgml.LoadError())
	}
	defer hgml.Shutdown()

	deviceCount, err := GetPPUDeviceCount()
	if err != nil {
		return nil, err
	}
	deviceInfos := make(map[string][]*types.PPUDeviceInfo)

	for deviceIndex := 0; deviceIndex < deviceCount; deviceIndex++ {
		device, ret := hgml.DeviceGetHandleByIndex(deviceIndex)
		if ret != hgml.Success {
			log.Errorf("get device info error: %s",
				fmt.Errorf("error getting device handle: %v", ret))
			continue
		}
		infos, err := collectDeviceInfo(device, walkMigInstances, GetDeviceFilePaths)
		if err != nil {
			log.Errorf("skip device %d: %v", deviceIndex, err)
			continue
		}
		for _, info := range infos {
			deviceInfos[info.ResourceType] = append(deviceInfos[info.ResourceType], info)
		}
	}

	return deviceInfos, nil
}

// ppuDevice is the whole-card hgml surface needed to describe one device.
// hgml.Device implements it; tests provide fakes without PPU hardware.
type ppuDevice interface {
	GetIndex() (int, hgml.Return)
	GetUUID() (string, hgml.Return)
	GetMaxMigDeviceCount() (int, hgml.Return)
}

// migDevice is the MIG-instance hgml surface needed to describe one instance.
type migDevice interface {
	GetName() (string, hgml.Return)
	GetUUID() (string, hgml.Return)
}

// migWalker enumerates the MIG instances of a device, invoking f for each.
type migWalker func(device ppuDevice, f func(md migDevice, giID, ciID int) error) error

// devicePathsFunc resolves the capability device files of one MIG instance.
type devicePathsFunc func(deviceIndex, giID, ciID int) ([]string, error)

// walkMigInstances is the production migWalker, backed by hgml via pkg/mig.
func walkMigInstances(device ppuDevice, f func(md migDevice, giID, ciID int) error) error {
	d, ok := device.(hgml.Device)
	if !ok {
		return fmt.Errorf("unsupported device handle type %T", device)
	}
	return mig.WalkMigInstances(d, func(_, md hgml.Device, giID, ciID int) error {
		return f(md, giID, ciID)
	})
}

// collectDeviceInfo describes one whole-card device: its MIG instances when
// MIG is configured, or the whole card when MIG is absent or unconfigured.
// A failed MIG probe or enumeration returns an error so the caller skips the
// device instead of advertising a MIG card as a whole PPU.
func collectDeviceInfo(device ppuDevice, walk migWalker, devicePaths devicePathsFunc) ([]*types.PPUDeviceInfo, error) {
	ppuDeviceIndex, ret := device.GetIndex()
	if ret != hgml.Success {
		return nil, fmt.Errorf("error getting ppu device index handle: %v", ret)
	}
	ppuDeviceUUID, ret := device.GetUUID()
	if ret != hgml.Success {
		return nil, fmt.Errorf("error getting ppu device uuid handle: %v", ret)
	}

	// Distinguish "MIG not present" from "MIG enumeration failed":
	// NotSupported is normal on non-MIG devices and a zero max count means no
	// MIG capacity, so the whole card is the correct advertisement; any other
	// probe failure is a real error and must not degrade to a whole card.
	maxMig, ret := device.GetMaxMigDeviceCount()
	switch {
	case ret == hgml.ErrorNotSupported, ret == hgml.Success && maxMig == 0:
		return []*types.PPUDeviceInfo{wholeCardDeviceInfo(ppuDeviceIndex, ppuDeviceUUID)}, nil
	case ret != hgml.Success:
		return nil, fmt.Errorf("error getting max MIG device count: %v", ret)
	}

	var infos []*types.PPUDeviceInfo
	if err := walk(device, func(md migDevice, giID, ciID int) error {
		info, err := buildMigDeviceInfo(md, ppuDeviceIndex, ppuDeviceUUID, giID, ciID, devicePaths)
		if err != nil {
			return err
		}
		infos = append(infos, info)
		log.Infof("Find mig device PPU %d, GI %d, CI %d, Device UUID: %s, MIG UUID: %s",
			ppuDeviceIndex, giID, ciID, ppuDeviceUUID, info.DeviceUUID)
		return nil
	}); err != nil {
		// A failed enumeration must not fall back to a whole-card or
		// partial-instance advertisement: skip the device entirely.
		return nil, fmt.Errorf("error walking MIG instances on device %d: %w", ppuDeviceIndex, err)
	}
	if len(infos) == 0 {
		// MIG-capable but no instances configured: the whole card is correct.
		return []*types.PPUDeviceInfo{wholeCardDeviceInfo(ppuDeviceIndex, ppuDeviceUUID)}, nil
	}
	return infos, nil
}

// buildMigDeviceInfo describes one MIG compute instance.
func buildMigDeviceInfo(md migDevice, ppuDeviceIndex int, ppuDeviceUUID string, giID, ciID int, devicePaths devicePathsFunc) (*types.PPUDeviceInfo, error) {
	ppuMigName, ret := md.GetName()
	if ret != hgml.Success {
		return nil, fmt.Errorf("error getting mig device name handle: %v", ret)
	}
	ppuMigUUID, ret := md.GetUUID()
	if ret != hgml.Success {
		return nil, fmt.Errorf("error getting mig device uuid handle: %v", ret)
	}
	migDeviceType, err := migDeviceTypeFromName(ppuMigName)
	if err != nil {
		return nil, err
	}
	paths, err := devicePaths(ppuDeviceIndex, giID, ciID)
	if err != nil {
		return nil, err
	}
	deviceMounts := []*pluginapi.DeviceSpec{
		{
			ContainerPath: fmt.Sprintf("%s%d", types.PPUDevicePathPrefix, ppuDeviceIndex),
			HostPath:      fmt.Sprintf("%s%d", types.PPUDevicePathPrefix, ppuDeviceIndex),
			Permissions:   types.DevicePermission,
		},
	}
	for _, devicePath := range paths {
		deviceMounts = append(deviceMounts, &pluginapi.DeviceSpec{
			ContainerPath: devicePath,
			HostPath:      devicePath,
			Permissions:   types.DevicePermission,
		})
	}
	return &types.PPUDeviceInfo{
		DeviceUUID:     ppuMigUUID,
		ResourceType:   migDeviceType,
		PPUDeviceIndex: ppuDeviceIndex,
		PPUDeviceUUID:  ppuDeviceUUID,
		DevicesMount:   deviceMounts,
	}, nil
}

// wholeCardDeviceInfo describes a device advertised as one whole PPU.
func wholeCardDeviceInfo(ppuDeviceIndex int, ppuDeviceUUID string) *types.PPUDeviceInfo {
	return &types.PPUDeviceInfo{
		DeviceUUID:     ppuDeviceUUID,
		ResourceType:   types.PPUDeviceType,
		PPUDeviceIndex: ppuDeviceIndex,
		PPUDeviceUUID:  ppuDeviceUUID,
		DevicesMount: []*pluginapi.DeviceSpec{
			{
				ContainerPath: fmt.Sprintf("%s%d", types.PPUDevicePathPrefix, ppuDeviceIndex),
				HostPath:      fmt.Sprintf("%s%d", types.PPUDevicePathPrefix, ppuDeviceIndex),
				Permissions:   types.DevicePermission,
			},
		},
	}
}

// migDeviceTypeFromName extracts the MIG spec suffix from a device name reported
// by hgml (e.g. "MIG 1u.1g1gb" -> " 1u.1g1gb", matching the historical [3:]
// slice). It rejects names too short to carry a spec so a malformed driver
// response cannot yield an empty resource type.
func migDeviceTypeFromName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if len(trimmed) <= 3 {
		return "", fmt.Errorf("unexpected MIG device name format: %q", name)
	}
	return trimmed[3:], nil
}
