/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package utils

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// proc/sysfs paths exposed by the PPU driver. NUMA topology is collected
// with plain file reads because hgml does not expose a GetNumaNodeId API.
const (
	ppuProcDir = "/proc/driver/alixpu/ppus"
	pciSysDir  = "/sys/bus/pci/devices"
)

// BuildDeviceNumaTopology collects the mapping from PPU device UUID to NUMA
// node ID.
//
// The PPU UUID and bus location are read from
// /proc/driver/alixpu/ppus/<pci-addr>/information, then the NUMA node is read
// from /sys/bus/pci/devices/<pci-addr>/numa_node. Everything is a plain file
// read, so no unsupported hgml API is called. Devices whose NUMA node cannot
// be read are recorded as -1 (unknown); topology-aware selection then degrades
// to a deterministic order, without affecting registration or allocation. The
// returned map is keyed by UUID, matching the device plugin's DeviceUUID.
func BuildDeviceNumaTopology() map[string]int {
	return buildDeviceNumaTopology(ppuProcDir, pciSysDir)
}

func buildDeviceNumaTopology(procDir, sysDir string) map[string]int {
	topo := make(map[string]int)
	entries, err := os.ReadDir(procDir)
	if err != nil {
		return topo
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		addr := e.Name()
		info, err := os.ReadFile(filepath.Join(procDir, addr, "information"))
		if err != nil {
			continue
		}
		uuid := parseInfoField(string(info), "PPU UUID")
		if uuid == "" {
			continue
		}
		topo[uuid] = readNumaNode(filepath.Join(sysDir, addr, "numa_node"))
	}
	return topo
}

// parseInfoField extracts the value of a "Key: value" line from the
// information text, trimming surrounding whitespace.
func parseInfoField(info, key string) string {
	for _, line := range strings.Split(info, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if strings.TrimSpace(k) == key {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// readNumaNode reads the sysfs numa_node file and returns -1 if it is missing
// or does not contain a valid integer.
func readNumaNode(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return -1
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return -1
	}
	return n
}
