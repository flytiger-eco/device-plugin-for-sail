/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package framework

import (
	"testing"
	"time"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/handler"
	"github.com/go-logr/logr"
	v1 "k8s.io/api/core/v1"
)

// TestDistributeNodeNonBlocking is a regression test: when a consumer is
// still busy with the previous snapshot (channel full), distributeNode must
// return immediately so the manager's main event loop is never stalled by a
// slow consumer. The previous unbuffered blocking fan-out could form a
// circular wait with a plugin blocking on sending a restart signal.
func TestDistributeNodeNonBlocking(t *testing.T) {
	busy := make(chan *v1.Node, 1)
	busy <- &v1.Node{}

	done := make(chan struct{})
	go func() {
		distributeNode([]chan *v1.Node{busy}, &v1.Node{}, logr.Discard())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("distributeNode blocked on a busy consumer")
	}

	free := make(chan *v1.Node, 1)
	distributeNode([]chan *v1.Node{free}, &v1.Node{}, logr.Discard())
	select {
	case <-free:
	case <-time.After(time.Second):
		t.Fatal("node not delivered to a free consumer")
	}
}

// TestManagerInitRetryAfterFailure is a CR-9 regression test: Init used to set
// m.inited=true on every error path via defer, so a failed Init poisoned every
// retry with "manager has been initialized".
func TestManagerInitRetryAfterFailure(t *testing.T) {
	m := NewManager()
	if err := NewPlugin(&testDevicePlugin{}, m, WithDevicePluginName("ppu")); err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}

	if err := m.Init(nil); err == nil {
		t.Fatal("Init(nil) must fail")
	}

	bad, err := handler.NewHandler(handler.WithConfig(&handler.Config{Plugins: []string{"missing"}}))
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	if err := m.Init(bad); err == nil {
		t.Fatal("Init with an unknown plugin must fail")
	}

	good, err := handler.NewHandler(handler.WithConfig(&handler.Config{Plugins: []string{"ppu"}}))
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	if err := m.Init(good); err != nil {
		t.Fatalf("Init retry after failure must succeed, got: %v", err)
	}

	// A successful Init still marks the manager initialized.
	if err := m.Init(good); err == nil {
		t.Fatal("second successful Init must be rejected")
	}
}
