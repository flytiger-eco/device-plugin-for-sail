/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

// Package cdi generates CDI (Container Device Interface) spec files for PPU
// devices and builds CDI-based Allocate responses.
package cdi

import (
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/cdifile"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/imex"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/types"
	log "k8s.io/klog/v2"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
	cdispec "tags.cncf.io/container-device-interface/specs-go"
)

const (
	// DefaultVendor is the default device vendor identifier used in CDI specs.
	DefaultVendor = "t-head.cn"
	// CDIPath is the default directory where CDI spec files are written.
	CDIPath = "/var/run/cdi"
	// PPUClass is the CDI device class used for PPU devices.
	PPUClass = "ppu"
)

// QualifiedName builds the fully qualified CDI device name in the form
// "vendor/class=deviceID".
func QualifiedName(vendor, class, deviceID string) string {
	return fmt.Sprintf("%s/%s=%s", vendor, class, deviceID)
}

// GeneratePPUCDISpec generates a CDI spec file for all PPU devices on this node.
// The spec maps each device UUID to its device nodes (default devices + per-PPU device).
// When the device map is empty, any previously written spec file is removed.
func GeneratePPUCDISpec(vendor, cdiPath string, devices map[string]*types.PPUDeviceInfo) error {
	if err := cdifile.ValidateVendor(vendor); err != nil {
		return err
	}
	fileName := fmt.Sprintf("%s_%s.json", vendor, PPUClass)
	filePath := path.Join(cdiPath, fileName)

	// With no devices, remove any spec left by a previous run so containerd
	// cannot keep resolving stale device names (mirrors the IMEX behavior).
	if len(devices) == 0 {
		err := os.Remove(filePath)
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("failed to remove PPU CDI spec %s: %w", filePath, err)
		}
		if err == nil {
			log.Infof("PPU CDI spec removed from %s (no devices)", filePath)
		}
		return nil
	}

	spec := &cdispec.Spec{
		Version: types.CDIVersion,
		Kind:    fmt.Sprintf("%s/%s", vendor, PPUClass),
		ContainerEdits: cdispec.ContainerEdits{
			DeviceNodes: defaultDeviceNodes(),
		},
		Devices: []cdispec.Device{},
	}

	for uuid, info := range devices {
		dev := cdispec.Device{
			Name:           uuid,
			ContainerEdits: cdispec.ContainerEdits{},
		}
		for _, mount := range info.DevicesMount {
			dev.ContainerEdits.DeviceNodes = append(dev.ContainerEdits.DeviceNodes, &cdispec.DeviceNode{
				Path:     mount.ContainerPath,
				HostPath: mount.HostPath,
			})
		}
		spec.Devices = append(spec.Devices, dev)
	}

	if err := os.MkdirAll(cdiPath, 0755); err != nil {
		return fmt.Errorf("failed to create CDI path %s: %w", cdiPath, err)
	}

	// PublishSpec validates the spec and writes it atomically (unique temp
	// file + rename + fsync). A validation or pre-rename write failure keeps
	// the previously published spec; a directory-fsync failure after rename
	// returns an error with the new spec already published.
	if err := cdifile.PublishSpec(filePath, spec); err != nil {
		return fmt.Errorf("failed to publish PPU CDI spec to %s: %w", filePath, err)
	}

	log.Infof("PPU CDI spec written to %s with %d device(s)", filePath, len(devices))
	return nil
}

func defaultDeviceNodes() []*cdispec.DeviceNode {
	nodes := make([]*cdispec.DeviceNode, 0, len(types.PPUDefaultDevicesPaths))
	for _, p := range types.PPUDefaultDevicesPaths {
		nodes = append(nodes, &cdispec.DeviceNode{
			Path:     p,
			HostPath: p,
		})
	}
	return nodes
}

// BuildCDIAllocateResponse builds a CDI-based Allocate response.
// Instead of DeviceSpec, it returns CDI device references in resp.CdiDevices.
func BuildCDIAllocateResponse(vendor string, deviceUUIDs []string, imexChannels imex.Channels, resp *pluginapi.ContainerAllocateResponse) {
	for _, uuid := range deviceUUIDs {
		resp.CdiDevices = append(resp.CdiDevices, &pluginapi.CDIDevice{
			Name: QualifiedName(vendor, PPUClass, uuid),
		})
	}

	if len(imexChannels) > 0 {
		channelIDs := make([]string, 0, len(imexChannels))
		for _, ch := range imexChannels {
			resp.CdiDevices = append(resp.CdiDevices, &pluginapi.CDIDevice{
				Name: imex.CDIQualifiedName(vendor, ch.ID),
			})
			channelIDs = append(channelIDs, ch.ID)
		}
		log.Infof("[IMEX] mount: mounted in this Allocate response (CDI references), channels=%s",
			strings.Join(channelIDs, ","))
	} else {
		log.Infof("[IMEX] mount: not mounted in this Allocate response (no active channels)")
	}
	log.Infof("CDI allocate: %d PPU device(s), %d IMEX channel(s)", len(deviceUUIDs), len(imexChannels))
}
