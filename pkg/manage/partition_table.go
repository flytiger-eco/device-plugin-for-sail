/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package manage

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Partition is a candidate device subset in the partition table (one topology
// combination for a given card count). Minors are PPU device indices
// (0..N-1, the same numbering as the device plugin's PPUDeviceIndex), not
// character-device minors.
type Partition struct {
	Minors           []int  `json:"minors"`
	RingBusBandwidth string `json:"ringBusBandwidth"`
	AllocationScore  int    `json:"allocationScore"`
}

// PartitionsByCount indexes a model's candidate partitions by card count
// (string "1".."8").
type PartitionsByCount map[string][]Partition

// PartitionTable maps model -> card count -> partition list.
type PartitionTable map[string]PartitionsByCount

// deviceManagerConf mirrors the DeviceManagerConf of the ppu-topology-config ConfigMap.
type deviceManagerConf struct {
	GPU struct {
		ModelsToPartitionTable PartitionTable `json:"modelsToPartitionTable"`
	} `json:"gpu"`
}

// ParsePartitionTable parses DeviceManagerConf JSON into a partition table.
func ParsePartitionTable(data []byte) (PartitionTable, error) {
	conf := &deviceManagerConf{}
	if err := json.Unmarshal(data, conf); err != nil {
		return nil, fmt.Errorf("failed to parse DeviceManagerConf: %w", err)
	}
	if len(conf.GPU.ModelsToPartitionTable) == 0 {
		return nil, fmt.Errorf("DeviceManagerConf has empty modelsToPartitionTable")
	}
	return conf.GPU.ModelsToPartitionTable, nil
}

// NormalizeModel normalizes a model name: strips the "PPU-" prefix, trims
// whitespace, and upper-cases it, so a node label ppu_name (e.g. ZW-M890L) can
// match a table key (e.g. PPU-ZW810).
func NormalizeModel(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	return strings.TrimPrefix(s, "PPU-")
}

// LookupModel looks up a model's partitions by its normalized name.
func (t PartitionTable) LookupModel(model string) (PartitionsByCount, bool) {
	want := NormalizeModel(model)
	if want == "" {
		return nil, false
	}
	// Determinism: when multiple keys normalize to the same name (a malformed
	// ConfigMap containing both PPU-ZW810 and ZW810), pick the lexicographically
	// smallest key to avoid non-deterministic selection from Go map iteration.
	var matchKey string
	var matchVal PartitionsByCount
	found := false
	for k, v := range t {
		if NormalizeModel(k) == want {
			if !found || k < matchKey {
				matchKey, matchVal, found = k, v, true
			}
		}
	}
	return matchVal, found
}

// parseBandwidth parses "321Gi" / "44Gi" / "165Mi" into a comparable value
// (converted to Mi by unit). On parse failure it returns 0, giving it the
// lowest priority in scoring.
func parseBandwidth(s string) int64 {
	s = strings.TrimSpace(s)
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9') {
		i++
	}
	if i == 0 {
		return 0
	}
	n, err := strconv.ParseInt(s[:i], 10, 64)
	if err != nil {
		return 0
	}
	unit := strings.ToLower(strings.TrimSpace(s[i:]))
	switch unit {
	case "gi":
		return n * 1024
	case "mi":
		return n
	default:
		return n
	}
}

// SelectBestPartition picks the best partition for size cards from a model's
// partition table:
//   - a partition's minors must be ⊆ available and ⊇ mustInclude (devices that
//     must be retained for init containers / restarts);
//   - scoring: higher allocationScore wins, then higher ringBusBandwidth
//     (clique bandwidth), then lexicographically smallest minors (determinism).
//
// It returns the selected partition's minors and ok; when no partition
// qualifies, ok=false and the caller falls back to NUMA selection.
func SelectBestPartition(byCount PartitionsByCount, available, mustInclude []int, size int) ([]int, bool) {
	if size <= 0 {
		return nil, false
	}
	parts := byCount[strconv.Itoa(size)]
	if len(parts) == 0 {
		return nil, false
	}
	availSet := make(map[int]bool, len(available))
	for _, m := range available {
		availSet[m] = true
	}
	mustSet := make(map[int]bool, len(mustInclude))
	for _, m := range mustInclude {
		mustSet[m] = true
	}
	var best *Partition
	bestScore := -1
	var bestBW int64 = -1
	for i := range parts {
		p := &parts[i]
		if len(p.Minors) != size {
			continue
		}
		// Reject malformed partitions (duplicate minors) to avoid emitting
		// duplicate device IDs.
		if hasDuplicateMinors(p.Minors) {
			continue
		}
		fits := true
		for _, m := range p.Minors {
			if !availSet[m] {
				fits = false
				break
			}
		}
		if !fits {
			continue
		}
		covered := true
		for m := range mustSet {
			if !containsInt(p.Minors, m) {
				covered = false
				break
			}
		}
		if !covered {
			continue
		}
		bw := parseBandwidth(p.RingBusBandwidth)
		if p.AllocationScore > bestScore ||
			(p.AllocationScore == bestScore && bw > bestBW) ||
			(p.AllocationScore == bestScore && bw == bestBW && best != nil && minorsLess(p.Minors, best.Minors)) {
			best = p
			bestScore = p.AllocationScore
			bestBW = bw
		}
	}
	if best == nil {
		return nil, false
	}
	out := append([]int(nil), best.Minors...)
	sort.Ints(out)
	return out, true
}

func containsInt(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// hasDuplicateMinors reports whether minors contains duplicate elements.
func hasDuplicateMinors(s []int) bool {
	seen := make(map[int]bool, len(s))
	for _, x := range s {
		if seen[x] {
			return true
		}
		seen[x] = true
	}
	return false
}

// minorsLess compares lexicographically (by length first, then element-wise)
// for a deterministic tie-break.
func minorsLess(a, b []int) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}
