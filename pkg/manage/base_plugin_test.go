/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package manage

import (
	"context"
	"testing"
	"time"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/handler"
	dpftypes "github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/types"
	"github.com/go-logr/logr"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func nodeWithPPU(quantity string) *v1.Node {
	return &v1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Status: v1.NodeStatus{
			Allocatable: v1.ResourceList{
				"t-head.cn/ppu": resource.MustParse(quantity),
			},
		},
	}
}

// A restart fires only after two consecutive zero ticks; after a restart,
// cooldown skips one tick; a healthy node resets the counter.
func TestHealthCheckNodeResourcesStreakAndCooldown(t *testing.T) {
	h, err := handler.NewHandler()
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	b := &BasePlugin{
		Handler:      h,
		Logger:       logr.Discard(),
		PluginName:   dpftypes.PluginName("ppu"),
		ResourceName: "t-head.cn/ppu",
	}
	ctx := context.Background()
	signals := h.GetSignals().PluginSignal

	assertNoSignal := func(step string) {
		t.Helper()
		select {
		case sig := <-signals:
			t.Fatalf("%s: unexpected restart signal %#v", step, sig)
		case <-time.After(100 * time.Millisecond):
		}
	}
	assertSignal := func(step string) {
		t.Helper()
		select {
		case <-signals:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: expected restart signal", step)
		}
	}

	// In production the sender is the stub health-check goroutine and the
	// consumer is the manager main loop; the test must call asynchronously,
	// otherwise the unbuffered PluginSignal self-deadlocks in one goroutine.
	runCheck := func(quantity string) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			b.HealthCheckNodeResources(ctx, nodeWithPPU(quantity))
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			// It may be blocked sending a signal; try consuming once before failing.
			select {
			case <-signals:
				t.Fatal("HealthCheckNodeResources blocked sending a signal the test did not expect")
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("HealthCheckNodeResources blocked unexpectedly")
			}
		}
	}

	runCheck("0") // streak=1
	assertNoSignal("first zero tick")

	done := make(chan struct{})
	go func() {
		defer close(done)
		b.HealthCheckNodeResources(ctx, nodeWithPPU("0")) // streak=2 → restart
	}()
	assertSignal("second consecutive zero tick")
	<-done

	runCheck("0") // cooldown
	assertNoSignal("cooldown tick")

	runCheck("0") // streak=1 again
	assertNoSignal("post-cooldown first zero tick")

	runCheck("8") // healthy resets streak
	runCheck("0") // streak=1
	assertNoSignal("zero tick after healthy reset")
}

// A missing resource (not yet reported) is not penalized, preserving the
// original semantics to avoid false positives during the registration window.
func TestHealthCheckNodeResourcesMissingResourceIgnored(t *testing.T) {
	h, err := handler.NewHandler()
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	b := &BasePlugin{
		Handler:      h,
		Logger:       logr.Discard(),
		PluginName:   dpftypes.PluginName("ppu"),
		ResourceName: "t-head.cn/ppu",
	}
	signals := h.GetSignals().PluginSignal

	for i := 0; i < 3; i++ {
		b.HealthCheckNodeResources(context.Background(), &v1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		})
	}
	select {
	case sig := <-signals:
		t.Fatalf("unexpected restart signal for missing resource: %#v", sig)
	case <-time.After(100 * time.Millisecond):
	}
}
