/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package command

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/cdifile"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/imex"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
)

func setDetectParams(t *testing.T, attempts int, interval, budget time.Duration) {
	t.Helper()
	oldA, oldI, oldB := nodeDetectAttempts, nodeDetectInterval, nodeDetectBudget
	nodeDetectAttempts, nodeDetectInterval, nodeDetectBudget = attempts, interval, budget
	t.Cleanup(func() { nodeDetectAttempts, nodeDetectInterval, nodeDetectBudget = oldA, oldI, oldB })
}

func stubDiscover(t *testing.T) {
	t.Helper()
	old := imexDiscover
	imexDiscover = func(ids []int, required bool) (imex.Channels, error) {
		if len(ids) != 1 || ids[0] != 0 || !required {
			t.Fatalf("discover(%v, %v), want ([0], true)", ids, required)
		}
		return imex.Channels{{ID: "0", Path: "/dev/alixpu-caps-imex-channels/channel0"}}, nil
	}
	t.Cleanup(func() { imexDiscover = old })
}

// Hand-written stubs (the vendored client-go does not include the fake
// package), following the same style as the pkg/imex tests.
type detectTestClient struct {
	kubernetes.Interface
	core typedcorev1.CoreV1Interface
}

func (c *detectTestClient) CoreV1() typedcorev1.CoreV1Interface { return c.core }

type detectTestCore struct {
	typedcorev1.CoreV1Interface
	nodes typedcorev1.NodeInterface
}

func (c *detectTestCore) Nodes() typedcorev1.NodeInterface { return c.nodes }

type detectTestNodes struct {
	typedcorev1.NodeInterface
	mu        sync.Mutex
	node      *v1.Node // nil → NotFound
	failFirst int
	slow      bool // block until the caller's ctx times out, simulating a hung apiserver
	gets      atomic.Int32
}

func (n *detectTestNodes) Get(ctx context.Context, name string, _ metav1.GetOptions) (*v1.Node, error) {
	if n.slow {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if int(n.gets.Add(1)) <= n.failFirst {
		return nil, errors.New("dial tcp 192.168.0.1:443: i/o timeout")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.node == nil {
		return nil, apierrors.NewNotFound(v1.Resource("nodes"), name)
	}
	return n.node.DeepCopy(), nil
}

func newDetectClient(node *v1.Node, failFirst int) *detectTestClient {
	return &detectTestClient{core: &detectTestCore{nodes: &detectTestNodes{node: node, failFirst: failFirst}}}
}

func staticNode(name string) *v1.Node {
	return &v1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: map[string]string{imex.DeployModeLabelKey: imex.StaticDeployMode},
		},
	}
}

func TestDetectNodeLabelImexChannelsStatic(t *testing.T) {
	t.Setenv("NODE_NAME", "node-1")
	stubDiscover(t)

	channels := detectNodeLabelImexChannels(context.Background(), newDetectClient(staticNode("node-1"), 0))
	if len(channels) != 1 || channels[0].ID != "0" {
		t.Fatalf("channels = %#v, want channel 0", channels)
	}
}

func TestDetectNodeLabelImexChannelsNonStaticNoRetry(t *testing.T) {
	t.Setenv("NODE_NAME", "node-1")
	// If the code wrongly retries, interval=1h makes the test noticeably slow,
	// exposing the bug.
	setDetectParams(t, 12, time.Hour, time.Hour)
	node := staticNode("node-1")
	node.Labels[imex.DeployModeLabelKey] = "dynamic"

	start := time.Now()
	if channels := detectNodeLabelImexChannels(context.Background(), newDetectClient(node, 0)); channels != nil {
		t.Fatalf("channels = %#v, want nil for dynamic label", channels)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("non-static label should be a definitive answer without retries, took %v", elapsed)
	}
}

func TestDetectNodeLabelImexChannelsRetriesTransientErrors(t *testing.T) {
	t.Setenv("NODE_NAME", "node-1")
	setDetectParams(t, 12, 10*time.Millisecond, 5*time.Second)
	stubDiscover(t)
	nodes := &detectTestNodes{node: staticNode("node-1"), failFirst: 2}
	client := &detectTestClient{core: &detectTestCore{nodes: nodes}}

	channels := detectNodeLabelImexChannels(context.Background(), client)
	if len(channels) != 1 {
		t.Fatalf("channels = %#v, want channel 0 after transient failures", channels)
	}
	if got := nodes.gets.Load(); got != 3 {
		t.Fatalf("node gets = %d, want 3 (2 failures + 1 success)", got)
	}
}

func TestDetectNodeLabelImexChannelsFailFastOnNotFound(t *testing.T) {
	t.Setenv("NODE_NAME", "node-1")
	setDetectParams(t, 12, 2*time.Second, time.Hour)

	start := time.Now()
	if channels := detectNodeLabelImexChannels(context.Background(), newDetectClient(nil, 0)); channels != nil {
		t.Fatalf("channels = %#v, want nil", channels)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("NotFound must fail fast without retries, took %v", elapsed)
	}
}

func TestDetectNodeLabelImexChannelsWallClockBudget(t *testing.T) {
	t.Setenv("NODE_NAME", "node-1")
	setDetectParams(t, 1000, 20*time.Millisecond, 100*time.Millisecond)

	start := time.Now()
	if channels := detectNodeLabelImexChannels(context.Background(), newDetectClient(nil, 1<<30)); channels != nil {
		t.Fatalf("channels = %#v, want nil after budget exhaustion", channels)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("wall-clock budget not honored, took %v", elapsed)
	}
}

func TestDetectNodeLabelImexChannelsContextCancellation(t *testing.T) {
	t.Setenv("NODE_NAME", "node-1")
	setDetectParams(t, 1000, 50*time.Millisecond, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	if channels := detectNodeLabelImexChannels(ctx, newDetectClient(nil, 1<<30)); channels != nil {
		t.Fatalf("channels = %#v, want nil after cancellation", channels)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("cancellation not honored, took %v", elapsed)
	}
}

func TestDetectNodeLabelImexChannelsDeviceNeverReady(t *testing.T) {
	t.Setenv("NODE_NAME", "node-1")
	setDetectParams(t, 1000, 10*time.Millisecond, 100*time.Millisecond)
	old := imexDiscover
	imexDiscover = func([]int, bool) (imex.Channels, error) {
		return nil, errors.New("channel device missing")
	}
	t.Cleanup(func() { imexDiscover = old })

	// label=static but the channel device never becomes ready: after exhausting
	// the budget, degrade to nil instead of exiting.
	if channels := detectNodeLabelImexChannels(context.Background(), newDetectClient(staticNode("node-1"), 0)); channels != nil {
		t.Fatalf("channels = %#v, want nil when device never ready", channels)
	}
}

// Regression test: when every GET consumes its full timeout, the per-GET
// timeout must be clamped to the remaining budget, so the total wall time is
// hard-bounded by nodeDetectBudget. The old (unclamped) implementation would
// exceed the budget in this case.
func TestDetectNodeLabelImexChannelsBudgetWithSlowGets(t *testing.T) {
	t.Setenv("NODE_NAME", "node-1")
	setDetectParams(t, 12, 100*time.Millisecond, 300*time.Millisecond)
	nodes := &detectTestNodes{slow: true}
	client := &detectTestClient{core: &detectTestCore{nodes: nodes}}

	start := time.Now()
	if channels := detectNodeLabelImexChannels(context.Background(), client); channels != nil {
		t.Fatalf("channels = %#v, want nil", channels)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("wall-clock budget not honored with slow GETs, took %v (budget 300ms)", elapsed)
	}
}

func setExplicitImexConfig(t *testing.T, ids string, required bool) {
	t.Helper()
	oldIDs, oldReq := imexChannelIDs, imexRequired
	imexChannelIDs, imexRequired = ids, required
	t.Cleanup(func() { imexChannelIDs, imexRequired = oldIDs, oldReq })
}

// CR-3 regression: an explicit but unparseable IMEX config must fail startup
// instead of warning and continuing with no IMEX. This holds even when
// required=false: required only governs whether the channel devices must
// exist, not whether operator config may be silently dropped.
func TestResolveIMEXChannelsInvalidExplicitConfig(t *testing.T) {
	for _, required := range []bool{true, false} {
		setExplicitImexConfig(t, "bogus", required)
		if _, err := resolveIMEXChannels(context.Background(), nil); err == nil {
			t.Fatalf("IMEX_CHANNEL_IDS=bogus required=%v: want startup error, got nil", required)
		}
	}
}

// A valid explicit config must keep flowing through startup resolution.
func TestResolveIMEXChannelsValidExplicitConfig(t *testing.T) {
	setExplicitImexConfig(t, "0", false)
	if _, err := resolveIMEXChannels(context.Background(), nil); err != nil {
		t.Fatalf("valid explicit config must not fail startup: %v", err)
	}
}

func TestResolveExplicitImexConfig(t *testing.T) {
	cases := []struct {
		name     string
		ids      string
		required bool
		want     []int
		wantErr  bool
	}{
		{"valid single", "0", true, []int{0}, false},
		{"valid padded", " 0 ", false, []int{0}, false},
		{"empty", "", true, nil, false},
		{"bogus required", "bogus", true, nil, true},
		{"bogus not required", "bogus", false, nil, true},
		{"mixed bogus", "0,x", true, nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, req, err := resolveExplicitImexConfig(c.ids, c.required)
			if c.wantErr {
				if err == nil {
					t.Fatalf("resolveExplicitImexConfig(%q, %v): want error, got ids=%v", c.ids, c.required, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveExplicitImexConfig(%q, %v): unexpected error: %v", c.ids, c.required, err)
			}
			if req != c.required {
				t.Errorf("required = %v, want %v", req, c.required)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("ids = %v, want %v", got, c.want)
			}
		})
	}
}

// CR-6 regression: a canary (--resource-suffix=-canary --enable-cdi) shares
// /var/run/cdi with production. Its CDI vendor must be scoped by the suffix so
// it publishes distinct spec files and qualified names instead of clobbering
// (or empty-set-removing) the production specs.
func TestScopedCDIVendor(t *testing.T) {
	cases := []struct{ vendor, suffix, want string }{
		{"t-head.cn", "", "t-head.cn"},
		{"t-head.cn", "-canary", "t-head.cn-canary"},
		{"custom.vendor.io", "-pref", "custom.vendor.io-pref"},
	}
	for _, c := range cases {
		if got := scopedCDIVendor(c.vendor, c.suffix); got != c.want {
			t.Errorf("scopedCDIVendor(%q, %q) = %q, want %q", c.vendor, c.suffix, got, c.want)
		}
	}
}

// Regression test (F2): RESOURCE_SUFFIX is appended to resource names and the
// CDI vendor; unsafe characters must fail startup before any file operation.
func TestValidateResourceSuffix(t *testing.T) {
	for _, s := range []string{"", "-canary", "-pref", "_x", ".v2", "a-b_c.d"} {
		if err := validateResourceSuffix(s); err != nil {
			t.Errorf("validateResourceSuffix(%q) = %v, want nil", s, err)
		}
	}
	for _, s := range []string{"/../../../../victim", "a/b", `a\b`, "a b", "!bad", "x/y"} {
		if err := validateResourceSuffix(s); err == nil {
			t.Errorf("validateResourceSuffix(%q) = nil, want error", s)
		}
	}
}

// A traversal suffix that slipped past suffix validation would still be
// caught by the vendor validation applied to the scoped vendor in RunE.
func TestScopedCDIVendorTraversalRejected(t *testing.T) {
	vendor := scopedCDIVendor("t-head.cn", "/../../../../victim")
	if err := cdifile.ValidateVendor(vendor); err == nil {
		t.Fatalf("scoped vendor %q passed validation, want error", vendor)
	}
}

func TestLoadPartitionTableNamespace(t *testing.T) {
	conf := `{"gpu":{"modelsToPartitionTable":{"SAIL-ZW810":{"1":[{"minors":[0],"allocationScore":1}]}}}}`
	mk := func(ns string) *fake.Clientset {
		return fake.NewSimpleClientset(&v1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "ppu-topology-config", Namespace: ns},
			Data:       map[string]string{"DeviceManagerConf": conf},
		})
	}
	t.Setenv("PARTITION_TABLE_NAMESPACE", "custom-ns")
	if table := loadPartitionTable(mk("custom-ns")); table == nil {
		t.Fatal("expected partition table from PARTITION_TABLE_NAMESPACE")
	}
	if table := loadPartitionTable(mk("kube-system")); table != nil {
		t.Fatal("must not read kube-system when PARTITION_TABLE_NAMESPACE is set")
	}
	t.Setenv("PARTITION_TABLE_NAMESPACE", "")
	if table := loadPartitionTable(mk("kube-system")); table == nil {
		t.Fatal("default namespace must stay kube-system")
	}
}
