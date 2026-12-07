/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

// Package utils provides PPU device discovery, device-file path resolution,
// and NUMA topology helpers for the SAIL device plugin.
package utils

import (
	"bufio"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/types"
	log "k8s.io/klog/v2"
)

// GetDeviceFilePaths returns the device file paths to mount for the MIG
// instance identified by (deviceIndex, gi, ci): the GI and CI capability
// device files under /dev/alixpu-caps.
func GetDeviceFilePaths(deviceIndex, gi, ci int) ([]string, error) {
	giDeviceFileMinor, err := getDeviceFileMinor(
		path.Join(types.DicPath,
			fmt.Sprintf("ppu%d", deviceIndex),
			types.MIGDir,
			fmt.Sprintf("gi%d", gi),
			types.AccessFile))
	if err != nil {
		return nil, fmt.Errorf("failed to get gi device file minor for device %d, gi %d: %w", deviceIndex, gi, err)
	}
	deviceFilePaths := []string{
		path.Join(types.PPUDeviceCapsDirectory,
			fmt.Sprintf("%s%s", types.PPUDeviceCapFile, giDeviceFileMinor)),
	}

	ciDeviceFileMinor, err := getDeviceFileMinor(
		path.Join(types.DicPath,
			fmt.Sprintf("ppu%d", deviceIndex),
			types.MIGDir,
			fmt.Sprintf("%s%d", types.PPUGiFilePrefix, gi),
			fmt.Sprintf("%s%d", types.PPUCiFilePrefix, ci),
			types.AccessFile))
	if err != nil {
		return nil, fmt.Errorf("failed to get ci device file minor for device %d, gi %d, ci %d: %w", deviceIndex, gi, ci, err)
	}
	deviceFilePaths = append(deviceFilePaths,
		path.Join(types.PPUDeviceCapsDirectory,
			fmt.Sprintf("%s%s", types.PPUDeviceCapFile, ciDeviceFileMinor)))

	return deviceFilePaths, nil
}

// getDeviceFileMinor reads the DeviceFileMinor entry from a driver capability
// access file.
func getDeviceFileMinor(fileName string) (string, error) {
	file, err := os.Open(fileName)
	if err != nil {
		return "", fmt.Errorf("failed to open file %s: %w", fileName, err)
	}
	defer func() {
		if cerr := file.Close(); cerr != nil {
			log.Warningf("failed to close file %s: %v", fileName, cerr)
		}
	}()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		pair := strings.Split(line, ":")
		if len(pair) != 2 {
			log.Warningf("Invalid key-value format %s", line)
			continue
		}
		key := strings.TrimSpace(pair[0])
		if key == types.DeviceFileMinorKey {
			return strings.TrimSpace(pair[1]), nil
		}
	}

	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("failed to get %s from file %s: %w",
			types.DeviceFileMinorKey, fileName, err)
	}

	return "", fmt.Errorf("failed to get %s from file %s",
		types.DeviceFileMinorKey, fileName)
}
