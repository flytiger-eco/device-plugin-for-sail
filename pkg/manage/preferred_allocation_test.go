/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package manage

import (
	"context"
	"reflect"
	"sort"
	"strconv"
	"testing"

	"github.com/go-logr/logr"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

func TestGetDevicePluginOptions_ReflectsFlag(t *testing.T) {
	on := &PPUDevicePlugin{EnablePreferredTopology: true}
	opt, err := on.GetDevicePluginOptions(context.TODO(), &pluginapi.Empty{})
	if err != nil || !opt.GetPreferredAllocationAvailable {
		t.Fatalf("enabled: want available true, got %v err %v", opt, err)
	}
	off := &PPUDevicePlugin{EnablePreferredTopology: false}
	opt, err = off.GetDevicePluginOptions(context.TODO(), &pluginapi.Empty{})
	if err != nil || opt.GetPreferredAllocationAvailable {
		t.Fatalf("disabled: want available false, got %v err %v", opt, err)
	}
}

func TestGetPreferredAllocation_PerContainerResponse(t *testing.T) {
	p := &PPUDevicePlugin{
		BasePlugin:              BasePlugin{Logger: logr.Discard()},
		EnablePreferredTopology: true,
		Topology: DeviceTopology{
			"d0": 0, "d1": 0, "d2": 0, "d3": 0,
			"d4": 1, "d5": 1, "d6": 1, "d7": 1,
		},
	}
	req := &pluginapi.PreferredAllocationRequest{
		ContainerRequests: []*pluginapi.ContainerPreferredAllocationRequest{
			{AvailableDeviceIDs: []string{"d0", "d1", "d2", "d3", "d4", "d5", "d6", "d7"}, AllocationSize: 4},
			{AvailableDeviceIDs: []string{"d4", "d5", "d6", "d7"}, MustIncludeDeviceIDs: []string{"d4"}, AllocationSize: 2},
		},
	}
	resp, err := p.GetPreferredAllocation(context.TODO(), req)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(resp.ContainerResponses) != 2 {
		t.Fatalf("want 2 container responses, got %d", len(resp.ContainerResponses))
	}
	first := resp.ContainerResponses[0].DeviceIDs
	if len(first) != 4 {
		t.Fatalf("c0 want 4, got %v", first)
	}
	// 8 cards split 4/4 across two NUMAs; a request of 4 should fully align to one NUMA.
	n := p.Topology[first[0]]
	for _, id := range first {
		if p.Topology[id] != n {
			t.Fatalf("c0 not aligned: %v", first)
		}
	}
	second := resp.ContainerResponses[1].DeviceIDs
	if len(second) != 2 || !contains(second, "d4") {
		t.Fatalf("c1 want 2 incl d4, got %v", second)
	}
}

func TestGetPreferredAllocation_PartitionPath(t *testing.T) {
	// Synthetic ZW810: count4 has only two cliques [0,1,2,3] / [4,5,6,7].
	uuidToIndex := map[string]int{}
	indexToUUID := map[int]string{}
	topo := DeviceTopology{}
	avail := []string{}
	for i := 0; i < 8; i++ {
		id := "u" + strconv.Itoa(i)
		uuidToIndex[id] = i
		indexToUUID[i] = id
		avail = append(avail, id)
		topo[id] = i / 4 // NUMA0: u0-3, NUMA1: u4-7
	}
	p := &PPUDevicePlugin{
		BasePlugin:              BasePlugin{Logger: logr.Discard()},
		EnablePreferredTopology: true,
		Topology:                topo,
		Model:                   "ZW810",
		Partitions: PartitionsByCount{"4": {
			{Minors: []int{0, 1, 2, 3}, RingBusBandwidth: "130Gi", AllocationScore: 1},
			{Minors: []int{4, 5, 6, 7}, RingBusBandwidth: "130Gi", AllocationScore: 1},
		}},
		UUIDToIndex: uuidToIndex,
		IndexToUUID: indexToUUID,
	}
	// All 8 cards available -> partition path picks clique [0,1,2,3] = u0,u1,u2,u3.
	req := &pluginapi.PreferredAllocationRequest{ContainerRequests: []*pluginapi.ContainerPreferredAllocationRequest{
		{AvailableDeviceIDs: avail, AllocationSize: 4},
	}}
	resp, err := p.GetPreferredAllocation(context.TODO(), req)
	if err != nil {
		t.Fatal(err)
	}
	got := resp.ContainerResponses[0].DeviceIDs
	want := []string{"u0", "u1", "u2", "u3"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("partition path want %v, got %v", want, got)
	}
	// No full clique available (u3,u7 missing) -> fall back to NUMA, still return 4.
	partial := []string{"u0", "u1", "u2", "u4", "u5", "u6"}
	req2 := &pluginapi.PreferredAllocationRequest{ContainerRequests: []*pluginapi.ContainerPreferredAllocationRequest{
		{AvailableDeviceIDs: partial, AllocationSize: 4},
	}}
	resp2, err := p.GetPreferredAllocation(context.TODO(), req2)
	if err != nil {
		t.Fatal(err)
	}
	got2 := resp2.ContainerResponses[0].DeviceIDs
	if len(got2) != 4 || !subsetOf(got2, partial) {
		t.Fatalf("fallback want 4 from partial, got %v", got2)
	}
}

func sortedCopy(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}

func TestPickPreferred_ZeroSize(t *testing.T) {
	got := pickPreferred([]string{"a", "b"}, nil, 0, DeviceTopology{"a": 0, "b": 0})
	if len(got) != 0 {
		t.Fatalf("size 0 must return empty, got %v", got)
	}
}

func TestPickPreferred_SingleNumaFullyAligned(t *testing.T) {
	avail := []string{"d0", "d1", "d2", "d3", "d4", "d5"}
	topo := DeviceTopology{"d0": 0, "d1": 0, "d2": 0, "d3": 1, "d4": 1, "d5": 1}
	got := pickPreferred(avail, nil, 3, topo)
	if len(got) != 3 {
		t.Fatalf("want 3, got %v", got)
	}
	// Must fall entirely within a single NUMA group.
	n := topo[got[0]]
	for _, id := range got {
		if topo[id] != n {
			t.Fatalf("not fully aligned: %v (numa %d vs %d)", got, topo[id], n)
		}
	}
}

func TestPickPreferred_MustIncludeHonored(t *testing.T) {
	avail := []string{"d0", "d1", "d2", "d3"}
	topo := DeviceTopology{"d0": 0, "d1": 0, "d2": 1, "d3": 1}
	got := pickPreferred(avail, []string{"d2"}, 3, topo)
	if len(got) != 3 {
		t.Fatalf("want 3, got %v", got)
	}
	if !contains(got, "d2") {
		t.Fatalf("mustInclude d2 missing: %v", got)
	}
	// Remaining slots should prefer d2's NUMA=1 (d3).
	if !contains(got, "d3") {
		t.Fatalf("expected d3 (same numa as must) to fill: %v", got)
	}
}

func TestPickPreferred_PrefersLargerGroupWhenNoMust(t *testing.T) {
	// NUMA0 has 4 cards, NUMA1 has 2; a request of 3 -> pick NUMA0 (larger, fully alignable).
	avail := []string{"a0", "a1", "a2", "a3", "b0", "b1"}
	topo := DeviceTopology{"a0": 0, "a1": 0, "a2": 0, "a3": 0, "b0": 1, "b1": 1}
	got := pickPreferred(avail, nil, 3, topo)
	for _, id := range got {
		if topo[id] != 0 {
			t.Fatalf("expected all from larger NUMA0, got %v", got)
		}
	}
}

func TestPickPreferred_SpansGroupsBestEffort(t *testing.T) {
	// 2 cards per group, request 3 -> no single group fits, greedy across groups, exactly 3.
	avail := []string{"a0", "a1", "b0", "b1", "c0", "c1"}
	topo := DeviceTopology{"a0": 0, "a1": 0, "b0": 1, "b1": 1, "c0": 2, "c1": 2}
	got := pickPreferred(avail, nil, 3, topo)
	if len(got) != 3 {
		t.Fatalf("want 3, got %v", got)
	}
	if !subsetOf(got, avail) {
		t.Fatalf("result not subset of available: %v", got)
	}
}

func TestPickPreferred_SizeExceedsAvailable(t *testing.T) {
	avail := []string{"d0", "d1"}
	got := pickPreferred(avail, nil, 5, DeviceTopology{"d0": 0, "d1": 0})
	if len(got) != 2 {
		t.Fatalf("should cap to available 2, got %v", got)
	}
}

func TestPickPreferred_UnknownTopologyStable(t *testing.T) {
	avail := []string{"d5", "d1", "d3", "d2"}
	got := pickPreferred(avail, nil, 2, nil)
	want := []string{"d1", "d2"} // sorted, take the first 2 for determinism
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unknown topo want stable %v, got %v", want, got)
	}
}

func TestPickPreferred_Deterministic(t *testing.T) {
	avail := []string{"d0", "d1", "d2", "d3", "d4", "d5"}
	topo := DeviceTopology{"d0": 0, "d1": 0, "d2": 1, "d3": 1, "d4": 2, "d5": 2}
	first := pickPreferred(avail, nil, 3, topo)
	for i := 0; i < 20; i++ {
		got := pickPreferred(avail, nil, 3, topo)
		if !reflect.DeepEqual(got, first) {
			t.Fatalf("non-deterministic: %v vs %v", got, first)
		}
	}
}

// Regression: mixed known/unknown NUMA with empty mustInclude must prefer the known group (unknown sorts last).
func TestPickPreferred_MixedUnknownNuma_EmptyMust(t *testing.T) {
	avail := []string{"k0", "k1", "k2", "k3", "x0", "x1", "x2", "x3"}
	topo := DeviceTopology{"k0": 0, "k1": 0, "k2": 0, "k3": 0, "x0": -1, "x1": -1, "x2": -1, "x3": -1}
	got := pickPreferred(avail, nil, 4, topo)
	want := []string{"k0", "k1", "k2", "k3"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("empty must should prefer known NUMA group, want %v got %v", want, got)
	}
}

// Variant: mustInclude is all unknown NUMA; remaining slots still prefer the known group.
func TestPickPreferred_MustAllUnknown(t *testing.T) {
	avail := []string{"k0", "k1", "k2", "x0", "x1"}
	topo := DeviceTopology{"k0": 0, "k1": 0, "k2": 0, "x0": -1, "x1": -1}
	got := pickPreferred(avail, []string{"x0"}, 3, topo)
	if !contains(got, "x0") || !contains(got, "k0") || !contains(got, "k1") {
		t.Fatalf("want x0+k0+k1 (known group fills remainder), got %v", got)
	}
}

func TestPickPreferred_ResultSubsetAndExactSize(t *testing.T) {
	avail := []string{"d0", "d1", "d2", "d3", "d4", "d5", "d6", "d7"}
	topo := DeviceTopology{"d0": 0, "d1": 0, "d2": 0, "d3": 0, "d4": 1, "d5": 1, "d6": 1, "d7": 1}
	for size := 1; size <= 8; size++ {
		got := pickPreferred(avail, []string{"d7"}, size, topo)
		if len(got) != size {
			t.Fatalf("size %d: got %d (%v)", size, len(got), got)
		}
		if !subsetOf(got, avail) {
			t.Fatalf("size %d: not subset %v", size, got)
		}
		if !contains(got, "d7") {
			t.Fatalf("size %d: must d7 missing %v", size, got)
		}
		if len(sortedCopy(got)) != len(dedup(got)) {
			t.Fatalf("size %d: duplicates %v", size, got)
		}
	}
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
func subsetOf(sub, super []string) bool {
	set := map[string]bool{}
	for _, x := range super {
		set[x] = true
	}
	for _, x := range sub {
		if !set[x] {
			return false
		}
	}
	return true
}
func dedup(s []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, x := range s {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
