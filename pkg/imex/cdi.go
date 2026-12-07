/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

// Package imex discovers PPU IMEX channel devices, watches the node
// deploy_mode label, and generates the corresponding CDI spec files.
package imex

import (
	"fmt"
	"os"
	"path"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/cdifile"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/types"
	log "k8s.io/klog/v2"
	cdispec "tags.cncf.io/container-device-interface/specs-go"
)

const (
	// CDIClass is the CDI device class used for IMEX channel devices.
	CDIClass = "imex-channel"
)

// GenerateImexCDISpec generates a CDI spec file for the given IMEX channels.
// When the channel list is empty, any previously written spec file is removed.
func GenerateImexCDISpec(channels Channels, vendor, cdiPath string) error {
	if err := cdifile.ValidateVendor(vendor); err != nil {
		return err
	}
	fileName := fmt.Sprintf("%s_%s.json", vendor, CDIClass)
	filePath := path.Join(cdiPath, fileName)
	if len(channels) == 0 {
		err := os.Remove(filePath)
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("failed to remove IMEX CDI spec %s: %w", filePath, err)
		}
		if err == nil {
			log.Infof("IMEX CDI spec removed from %s", filePath)
		}
		return nil
	}

	spec := &cdispec.Spec{
		Version: types.CDIVersion,
		Kind:    fmt.Sprintf("%s/%s", vendor, CDIClass),
		Devices: []cdispec.Device{},
	}

	for _, ch := range channels {
		spec.Devices = append(spec.Devices, cdispec.Device{
			Name: ch.ID,
			ContainerEdits: cdispec.ContainerEdits{
				DeviceNodes: []*cdispec.DeviceNode{
					{
						Path:     ch.Path,
						HostPath: ch.HostPath,
					},
				},
			},
		})
	}

	if err := os.MkdirAll(cdiPath, 0755); err != nil {
		return fmt.Errorf("failed to create CDI path %s: %w", cdiPath, err)
	}

	// PublishSpec validates the spec and writes it atomically (unique temp
	// file + rename + fsync) so containerd never reads a half-written or
	// invalid spec when channels are enabled/disabled dynamically. A
	// validation or pre-rename write failure keeps the previously published
	// spec; a directory-fsync failure after rename returns an error with the
	// new spec already published.
	if err := cdifile.PublishSpec(filePath, spec); err != nil {
		return fmt.Errorf("failed to publish IMEX CDI spec to %s: %w", filePath, err)
	}

	log.Infof("IMEX CDI spec written to %s with %d channel(s)", filePath, len(channels))
	return nil
}

// CDIQualifiedName builds the fully qualified CDI name of an IMEX channel in
// the form "vendor/class=channelID".
func CDIQualifiedName(vendor string, channelID string) string {
	return fmt.Sprintf("%s/%s=%s", vendor, CDIClass, channelID)
}
