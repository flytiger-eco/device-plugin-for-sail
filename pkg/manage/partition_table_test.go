/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package manage

import (
	"reflect"
	"testing"
)

const zw810Conf = `{"gpu":{"modelsToPartitionTable":{"PPU-ZW810":{
  "2":[{"minors":[0,1],"ringBusBandwidth":"44Gi","allocationScore":1},
       {"minors":[0,2],"ringBusBandwidth":"84Gi","allocationScore":1},
       {"minors":[2,3],"ringBusBandwidth":"44Gi","allocationScore":1}],
  "4":[{"minors":[0,1,2,3],"ringBusBandwidth":"130Gi","allocationScore":1},
       {"minors":[4,5,6,7],"ringBusBandwidth":"130Gi","allocationScore":1}]
}}}}`

func mustTable(t *testing.T) PartitionTable {
	t.Helper()
	tb, err := ParsePartitionTable([]byte(zw810Conf))
	if err != nil {
		t.Fatal(err)
	}
	return tb
}

func TestParsePartitionTable(t *testing.T) {
	tb := mustTable(t)
	if _, ok := tb["PPU-ZW810"]; !ok {
		t.Fatalf("missing model: %v", tb)
	}
	if _, err := ParsePartitionTable([]byte(`{}`)); err == nil {
		t.Fatal("empty table should error")
	}
	if _, err := ParsePartitionTable([]byte(`not json`)); err == nil {
		t.Fatal("invalid json should error")
	}
}

func TestNormalizeAndLookupModel(t *testing.T) {
	cases := map[string]string{"PPU-ZW810": "ZW810", "ZW-M890L": "ZW-M890L", " ppu-zw810 ": "ZW810"} //nolint:gocritic // intentional whitespace to test trimming
	for in, want := range cases {
		if got := NormalizeModel(in); got != want {
			t.Fatalf("NormalizeModel(%q)=%q want %q", in, got, want)
		}
	}
	tb := mustTable(t)
	if _, ok := tb.LookupModel("ZW810"); !ok {
		t.Fatal("ZW810 should match PPU-ZW810")
	}
	if _, ok := tb.LookupModel("ppu-zw810"); !ok {
		t.Fatal("case/prefix insensitive match failed")
	}
	if _, ok := tb.LookupModel("NOPE"); ok {
		t.Fatal("unknown model should not match")
	}
}

func TestParseBandwidth(t *testing.T) {
	cases := map[string]int64{"321Gi": 321 * 1024, "44Gi": 44 * 1024, "165Mi": 165, "": 0, "abc": 0}
	for in, want := range cases {
		if got := parseBandwidth(in); got != want {
			t.Fatalf("parseBandwidth(%q)=%d want %d", in, got, want)
		}
	}
}

func TestSelectBestPartition_Clique(t *testing.T) {
	tb := mustTable(t)
	byCount, _ := tb.LookupModel("ZW810")
	// All 8 cards available; count4's two cliques are equal -> lexicographic pick [0,1,2,3].
	got, ok := SelectBestPartition(byCount, []int{0, 1, 2, 3, 4, 5, 6, 7}, nil, 4)
	if !ok || !reflect.DeepEqual(got, []int{0, 1, 2, 3}) {
		t.Fatalf("want [0 1 2 3], got %v ok=%v", got, ok)
	}
	// Only clique2 available -> [4,5,6,7].
	got, ok = SelectBestPartition(byCount, []int{4, 5, 6, 7}, nil, 4)
	if !ok || !reflect.DeepEqual(got, []int{4, 5, 6, 7}) {
		t.Fatalf("want [4 5 6 7], got %v ok=%v", got, ok)
	}
	// No full clique available -> fall back (ok=false).
	_, ok = SelectBestPartition(byCount, []int{0, 1, 2, 4, 5, 6}, nil, 4)
	if ok {
		t.Fatal("no full clique available should return ok=false")
	}
}

func TestSelectBestPartition_BandwidthPreference(t *testing.T) {
	tb := mustTable(t)
	byCount, _ := tb.LookupModel("ZW810")
	// count2: [0,2] 84Gi > [0,1] 44Gi; available [0,1,2] -> pick [0,2].
	got, ok := SelectBestPartition(byCount, []int{0, 1, 2}, nil, 2)
	if !ok || !reflect.DeepEqual(got, []int{0, 2}) {
		t.Fatalf("want [0 2] (higher bw), got %v ok=%v", got, ok)
	}
}

func TestSelectBestPartition_MustInclude(t *testing.T) {
	tb := mustTable(t)
	byCount, _ := tb.LookupModel("ZW810")
	// mustInclude [3] -> only [2,3] contains 3 ([0,1]/[0,2] do not), forcing [2,3].
	got, ok := SelectBestPartition(byCount, []int{0, 1, 2, 3}, []int{3}, 2)
	if !ok || !reflect.DeepEqual(got, []int{2, 3}) {
		t.Fatalf("want [2 3] covering must, got %v ok=%v", got, ok)
	}
	// mustInclude conflicts with available partitions -> false.
	_, ok = SelectBestPartition(byCount, []int{0, 1}, []int{3}, 2)
	if ok {
		t.Fatal("must not coverable should return false")
	}
}

func TestSelectBestPartition_ScorePriority(t *testing.T) {
	byCount := PartitionsByCount{"2": {
		{Minors: []int{0, 1}, RingBusBandwidth: "999Gi", AllocationScore: 1},
		{Minors: []int{2, 3}, RingBusBandwidth: "10Gi", AllocationScore: 5},
	}}
	got, ok := SelectBestPartition(byCount, []int{0, 1, 2, 3}, nil, 2)
	if !ok || !reflect.DeepEqual(got, []int{2, 3}) {
		t.Fatalf("higher allocationScore should win, got %v ok=%v", got, ok)
	}
}

func TestSelectBestPartition_NoPartitionsForSize(t *testing.T) {
	tb := mustTable(t)
	byCount, _ := tb.LookupModel("ZW810")
	if _, ok := SelectBestPartition(byCount, []int{0, 1, 2, 3}, nil, 3); ok {
		t.Fatal("no count3 partitions should return false")
	}
	if _, ok := SelectBestPartition(byCount, []int{0, 1}, nil, 0); ok {
		t.Fatal("size 0 should return false")
	}
}

func TestSelectBestPartition_Deterministic(t *testing.T) {
	tb := mustTable(t)
	byCount, _ := tb.LookupModel("ZW810")
	first, _ := SelectBestPartition(byCount, []int{0, 1, 2, 3, 4, 5, 6, 7}, nil, 4)
	for i := 0; i < 20; i++ {
		got, _ := SelectBestPartition(byCount, []int{0, 1, 2, 3, 4, 5, 6, 7}, nil, 4)
		if !reflect.DeepEqual(got, first) {
			t.Fatalf("non-deterministic %v vs %v", got, first)
		}
	}
}

// Regression: a malformed partition with duplicate minors must be rejected.
func TestSelectBestPartition_DuplicateMinors(t *testing.T) {
	byCount := PartitionsByCount{"2": {{Minors: []int{0, 0}, AllocationScore: 1}}}
	if _, ok := SelectBestPartition(byCount, []int{0, 1}, nil, 2); ok {
		t.Fatal("duplicate-minors partition must be rejected")
	}
}

// Regression: when two keys normalize to the same name, lookup must be deterministic (lexicographically smallest key wins).
func TestLookupModel_CollisionDeterministic(t *testing.T) {
	tb := PartitionTable{
		"PPU-ZW810": PartitionsByCount{"1": {{Minors: []int{0}, AllocationScore: 1}}},
		"ZW810":     PartitionsByCount{"1": {{Minors: []int{7}, AllocationScore: 9}}},
	}
	first, ok := tb.LookupModel("ZW810")
	if !ok {
		t.Fatal("should match normalized model")
	}
	for i := 0; i < 100; i++ {
		got, _ := tb.LookupModel("ZW810")
		if !reflect.DeepEqual(got, first) {
			t.Fatalf("non-deterministic lookup: %v vs %v", got, first)
		}
	}
	if first["1"][0].Minors[0] != 0 {
		t.Fatalf("expected lexicographically-smallest key PPU-ZW810 content, got %v", first)
	}
}
