/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package imex

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
)

func TestNodeLabelChannelProviderApplyNode(t *testing.T) {
	var syncCalls atomic.Int32
	provider := NewNodeLabelChannelProvider(nil, "node-1", nil, func(channels Channels) error {
		call := syncCalls.Add(1)
		switch call {
		case 1:
			if len(channels) != 1 || channels[0].ID != "0" {
				t.Fatalf("enabled channels = %#v, want channel 0", channels)
			}
		case 2:
			if len(channels) != 0 {
				t.Fatalf("disabled channels = %#v, want none", channels)
			}
		}
		return nil
	})
	provider.discover = func(ids []int, required bool) (Channels, error) {
		if len(ids) != 1 || ids[0] != 0 || !required {
			t.Fatalf("discover(%v, %v), want ([0], true)", ids, required)
		}
		return testChannel0(), nil
	}

	dynamicNode := testNode("node-1", "dynamic")
	if err := provider.applyNode(dynamicNode); err != nil {
		t.Fatalf("apply dynamic node: %v", err)
	}
	if got := provider.Channels(); len(got) != 0 {
		t.Fatalf("dynamic channels = %#v, want none", got)
	}

	staticNode := testNode("node-1", StaticDeployMode)
	if err := provider.applyNode(staticNode); err != nil {
		t.Fatalf("apply static node: %v", err)
	}
	if got := provider.Channels(); len(got) != 1 || got[0].ID != "0" {
		t.Fatalf("static channels = %#v, want channel 0", got)
	}
	if err := provider.applyNode(staticNode); err != nil {
		t.Fatalf("reapply static node: %v", err)
	}
	if got := syncCalls.Load(); got != 1 {
		t.Fatalf("sync calls before disable = %d, want 1", got)
	}

	if err := provider.applyNode(dynamicNode); err != nil {
		t.Fatalf("switch to dynamic: %v", err)
	}
	if got := provider.Channels(); len(got) != 0 {
		t.Fatalf("channels after static -> dynamic = %#v, want none", got)
	}
	if got := syncCalls.Load(); got != 2 {
		t.Fatalf("sync calls after disable = %d, want 2", got)
	}
}

func TestNodeLabelChannelProviderRunObservesLabelUpdate(t *testing.T) {
	node := testNode("node-1", StaticDeployMode)
	nodes := &watchTestNodes{
		node:         node,
		watcher:      watch.NewRaceFreeFake(),
		watchStarted: make(chan struct{}),
	}
	client := &watchTestClient{core: &watchTestCore{nodes: nodes, events: &recordingEvents{}}}
	provider := NewNodeLabelChannelProvider(client, node.Name, testChannel0(), nil)
	provider.discover = func([]int, bool) (Channels, error) { return testChannel0(), nil }

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		provider.Run(ctx)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("provider did not stop after context cancellation")
		}
	}()

	select {
	case <-nodes.watchStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for node watch to start")
	}

	nodes.watcher.Modify(testNode(node.Name, "dynamic"))

	waitForTestCondition(t, func() bool { return len(provider.Channels()) == 0 }, "IMEX injection to be disabled")
}

type watchTestClient struct {
	kubernetes.Interface
	core typedcorev1.CoreV1Interface
}

func (c *watchTestClient) CoreV1() typedcorev1.CoreV1Interface { return c.core }

type watchTestCore struct {
	typedcorev1.CoreV1Interface
	nodes  typedcorev1.NodeInterface
	events typedcorev1.EventInterface
}

func (c *watchTestCore) Nodes() typedcorev1.NodeInterface { return c.nodes }

func (c *watchTestCore) Events(string) typedcorev1.EventInterface { return c.events }

// recordingEvents records created Events so tests can assert that state
// transitions are observable.
type recordingEvents struct {
	typedcorev1.EventInterface
	mu     sync.Mutex
	events []*v1.Event
}

func (e *recordingEvents) Create(_ context.Context, event *v1.Event, _ metav1.CreateOptions) (*v1.Event, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, event)
	return event, nil
}

func (e *recordingEvents) hasReason(reason string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ev := range e.events {
		if ev.Reason == reason {
			return true
		}
	}
	return false
}

type watchTestNodes struct {
	typedcorev1.NodeInterface
	mu           sync.RWMutex
	node         *v1.Node
	watcher      *watch.RaceFreeFakeWatcher
	watchStarted chan struct{}
	watchOnce    sync.Once
}

func (n *watchTestNodes) Get(context.Context, string, metav1.GetOptions) (*v1.Node, error) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.node.DeepCopy(), nil
}

func (n *watchTestNodes) Watch(context.Context, metav1.ListOptions) (watch.Interface, error) {
	n.watchOnce.Do(func() { close(n.watchStarted) })
	return n.watcher, nil
}

func testNode(name, deployMode string) *v1.Node {
	return &v1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				DeployModeLabelKey: deployMode,
			},
		},
	}
}

func testChannel0() Channels {
	return Channels{{
		ID:       "0",
		Path:     "/dev/alixpu-caps-imex-channels/channel0",
		HostPath: "/dev/alixpu-caps-imex-channels/channel0",
	}}
}

func waitForTestCondition(t *testing.T, condition func() bool, description string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", description)
}

func TestNodeLabelChannelProviderResyncFallback(t *testing.T) {
	node := testNode("node-1", "dynamic")
	nodes := &watchTestNodes{
		node:         node,
		watcher:      watch.NewRaceFreeFake(),
		watchStarted: make(chan struct{}),
	}
	events := &recordingEvents{}
	client := &watchTestClient{core: &watchTestCore{nodes: nodes, events: events}}
	provider := NewNodeLabelChannelProvider(client, node.Name, nil, nil)
	provider.discover = func([]int, bool) (Channels, error) { return testChannel0(), nil }
	provider.resyncEvery = 50 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		provider.Run(ctx)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("provider did not stop after context cancellation")
		}
	}()

	select {
	case <-nodes.watchStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for node watch to start")
	}

	// The watch delivers no events: the label flip can only be observed
	// through the resync loop's fresh GET.
	nodes.mu.Lock()
	nodes.node = testNode(node.Name, StaticDeployMode)
	nodes.mu.Unlock()

	waitForTestCondition(t, func() bool { return len(provider.Channels()) == 1 },
		"resync to enable IMEX channel 0")
	waitForTestCondition(t, func() bool { return events.hasReason("IMEXChannelsEnabled") },
		"IMEXChannelsEnabled event to be recorded")
}
