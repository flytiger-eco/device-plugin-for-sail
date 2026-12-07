/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package manage

import (
	"context"
	"sort"

	"google.golang.org/grpc"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

// DeviceTopology maps a device ID to its NUMA node number; -1 means unknown.
// It is an immutable snapshot: captured once from proc/sysfs during Init and
// read-only afterward, used by GetPreferredAllocation for stateless,
// Pod-identity-free topology-aligned selection.
type DeviceTopology map[string]int

// unknownNuma is the placeholder used when NUMA is unavailable.
const unknownNuma = -1

// pickPreferred selects exactly size devices from available (unioned with
// mustInclude), preferring topology-aligned (same-NUMA) groups. It is a pure,
// deterministic function that depends on neither Pod identity nor the apiserver.
//
// Rules:
//  1. mustInclude is taken first (deduplicated); kubelet uses it to express
//     devices that must be retained for init containers / restarts.
//  2. Remaining slots are filled greedily in group-preference order: the NUMA
//     of mustInclude first (co-locate with it), then larger groups and smaller
//     NUMA numbers; unknown NUMA (-1) sorts last. This ordering guarantees full
//     alignment when a single group can hold the request, and co-location when
//     mustInclude pins a NUMA.
//  3. If no single group fits, fill across groups in the same order (best-effort
//     alignment).
//  4. The result is exactly size devices (defensively capped to the available
//     count when size exceeds it) and is a subset of available ∪ mustInclude.
func pickPreferred(available, mustInclude []string, size int, topo DeviceTopology) []string {
	if size <= 0 {
		return []string{}
	}
	availSet := make(map[string]bool, len(available))
	for _, id := range available {
		availSet[id] = true
	}
	chosen := make([]string, 0, size)
	chosenSet := make(map[string]bool, size)
	for _, id := range mustInclude {
		if chosenSet[id] {
			continue
		}
		chosen = append(chosen, id)
		chosenSet[id] = true
	}
	if len(chosen) >= size {
		return chosen[:size]
	}
	remaining := make([]string, 0, len(availSet))
	for id := range availSet {
		if !chosenSet[id] {
			remaining = append(remaining, id)
		}
	}
	sort.Strings(remaining)
	need := size - len(chosen)
	if need > len(remaining) {
		need = len(remaining)
	}
	if need == 0 {
		return chosen
	}

	// Group by NUMA (remaining is already sorted, so each group is ordered).
	groups := make(map[int][]string)
	for _, id := range remaining {
		n := unknownNuma
		if topo != nil {
			if v, ok := topo[id]; ok {
				n = v
			}
		}
		groups[n] = append(groups[n], id)
	}
	// Use the NUMA of mustInclude as the preferred group.
	prefNuma := unknownNuma
	for _, id := range chosen {
		if topo != nil {
			if n, ok := topo[id]; ok && n >= 0 {
				prefNuma = n
				break
			}
		}
	}
	order := make([]int, 0, len(groups))
	for n := range groups {
		order = append(order, n)
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		// Preferred NUMA first, but only when a known preference exists: the
		// prefNuma=-1 sentinel must not treat the unknown group as preferred,
		// otherwise an empty mustInclude would sort the unknown group first,
		// violating "unknown sorts last".
		if prefNuma >= 0 && (a == prefNuma) != (b == prefNuma) {
			return a == prefNuma
		}
		// Unknown NUMA sorts last.
		if (a == unknownNuma) != (b == unknownNuma) {
			return b == unknownNuma
		}
		// Larger groups first (more likely to fully align).
		if len(groups[a]) != len(groups[b]) {
			return len(groups[a]) > len(groups[b])
		}
		return a < b
	})

	filled := make([]string, 0, need)
	for _, n := range order {
		take := need - len(filled)
		if take > len(groups[n]) {
			take = len(groups[n])
		}
		filled = append(filled, groups[n][:take]...)
		if len(filled) == need {
			break
		}
	}
	return append(chosen, filled...)
}

// numaOf returns the device's NUMA node (-1 if unknown), for logging.
func (t DeviceTopology) numaOf(id string) int {
	if t == nil {
		return unknownNuma
	}
	if n, ok := t[id]; ok {
		return n
	}
	return unknownNuma
}

// GetDevicePluginOptions implements DevicePluginGetDevicePluginOptionsInterface.
// It declares GetPreferredAllocationAvailable to kubelet only when
// preferred-topology is enabled, keeping the capability advertisement honest
// (avoiding the inconsistency of declaring true but returning an empty set).
func (t *PPUDevicePlugin) GetDevicePluginOptions(_ context.Context, _ *pluginapi.Empty) (*pluginapi.DevicePluginOptions, error) {
	return &pluginapi.DevicePluginOptions{
		PreStartRequired:                false,
		GetPreferredAllocationAvailable: t.EnablePreferredTopology,
	}, nil
}

// GetPreferredAllocation implements DevicePluginGetPreferredAllocationInterface:
// scheduler-less local topology-aware allocation. kubelet calls it per container
// during admission (the Pod is already bound to this node), passing the available
// device pool / must-include devices / count. The plugin picks a preferred set
// aligned by NUMA; kubelet allocates accordingly and then calls Allocate (standard
// mode mounts by req.DevicesIds). It is stateless and uses no Pod identity.
func (t *PPUDevicePlugin) GetPreferredAllocation(_ context.Context, in *pluginapi.PreferredAllocationRequest, _ ...grpc.CallOption) (*pluginapi.PreferredAllocationResponse, error) {
	resp := &pluginapi.PreferredAllocationResponse{}
	for _, cr := range in.GetContainerRequests() {
		size := int(cr.GetAllocationSize())
		picked, mode := t.pickForContainer(cr.GetAvailableDeviceIDs(), cr.GetMustIncludeDeviceIDs(), size)
		if t.Logger.GetSink() != nil {
			numas := make([]int, 0, len(picked))
			for _, id := range picked {
				numas = append(numas, t.Topology.numaOf(id))
			}
			t.Logger.Info("[PreferredAlloc] picked devices",
				"mode", mode, "model", t.Model, "size", size, "available", len(cr.GetAvailableDeviceIDs()),
				"mustInclude", cr.GetMustIncludeDeviceIDs(), "picked", picked, "numaNodes", numas)
		}
		resp.ContainerResponses = append(resp.ContainerResponses, &pluginapi.ContainerPreferredAllocationResponse{
			DeviceIDs: picked,
		})
	}
	return resp, nil
}

// pickForContainer selects devices for a single container request: it prefers
// partition-table clique selection (minors ⊆ available and ⊇ mustInclude, scored
// by allocationScore / bandwidth), falling back to NUMA selection when no
// partition fits or the mapping is incomplete. It returns the picked UUIDs and
// the mode ("partition" or "numa").
func (t *PPUDevicePlugin) pickForContainer(available, mustInclude []string, size int) ([]string, string) {
	if len(t.Partitions) > 0 && t.UUIDToIndex != nil && t.IndexToUUID != nil {
		availMinors := make([]int, 0, len(available))
		for _, id := range available {
			if m, ok := t.UUIDToIndex[id]; ok {
				availMinors = append(availMinors, m)
			}
		}
		mustMinors := make([]int, 0, len(mustInclude))
		mustMapped := true
		for _, id := range mustInclude {
			if m, ok := t.UUIDToIndex[id]; ok {
				mustMinors = append(mustMinors, m)
			} else {
				mustMapped = false
			}
		}
		// mustInclude must be fully mappable; otherwise the partition path cannot
		// guarantee retaining them, so fall back to NUMA.
		if mustMapped {
			if minors, ok := SelectBestPartition(t.Partitions, availMinors, mustMinors, size); ok {
				picked := make([]string, 0, len(minors))
				for _, m := range minors {
					if id, ok := t.IndexToUUID[m]; ok {
						picked = append(picked, id)
					}
				}
				if len(picked) == size {
					return picked, "partition"
				}
			}
		}
	}
	return pickPreferred(available, mustInclude, size, t.Topology), "numa"
}
