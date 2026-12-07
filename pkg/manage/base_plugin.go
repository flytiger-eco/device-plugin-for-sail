/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

// Package manage implements the PPU device plugin: device discovery, Allocate
// handling, scheduler-less topology-aware preferred allocation, and node
// resource health checks.
package manage

import (
	"context"
	"fmt"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/handler"
	dpftypes "github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/types"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/imex"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/types"
	"github.com/go-logr/logr"
	v1 "k8s.io/api/core/v1"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

// BasePlugin holds the common fields and behavior for the PPU device plugin:
// handler, logger, resource name, plugin name, default devices, IMEX channels,
// and CDI configuration, plus default device-node construction and node
// resource health checks (which trigger a plugin restart). PPUDevicePlugin
// reuses it via embedding and overrides only its own Allocate / BuildDevices.
type BasePlugin struct {
	Handler        *handler.Handler
	Logger         logr.Logger
	PluginName     dpftypes.PluginName
	ResourceName   string
	DefaultDevices []*pluginapi.DeviceSpec
	ImexChannels   imex.Channels
	// ImexChannelProvider overrides the startup snapshot when channel injection
	// is controlled dynamically by the node deploy-mode label.
	ImexChannelProvider imex.ChannelProvider
	EnableCDI           bool
	CDIVendor           string

	// zeroStreak/cooldown guard against restart flapping in the node resource
	// health check: a restart fires only after two consecutive ticks read 0, and
	// after a restart cooldown skips subsequent ticks to let kubelet re-report.
	// Accessed serially by this plugin's health-check goroutine only (the manager
	// runs one goroutine per stub).
	zeroStreak int
	cooldown   int
}

// initBase sets the shared handler/logger and builds the default device nodes
// that every PPU must mount. Each concrete plugin's Init calls this before
// running its own specific logic.
func (b *BasePlugin) initBase(h *handler.Handler, logger logr.Logger) {
	b.Handler = h
	b.Logger = logger
	b.DefaultDevices = make([]*pluginapi.DeviceSpec, 0, len(types.PPUDefaultDevicesPaths))
	for _, devicePath := range types.PPUDefaultDevicesPaths {
		b.DefaultDevices = append(b.DefaultDevices, &pluginapi.DeviceSpec{
			HostPath:      devicePath,
			ContainerPath: devicePath,
			Permissions:   types.DevicePermission,
		})
	}
}

// Enabled implements DevicePluginEnabledInterface; it is always enabled by default.
func (b *BasePlugin) Enabled() bool {
	return true
}

// currentImexChannels returns the channels allowed for this Allocate request.
// Manual IMEX configuration keeps using the startup snapshot; label-managed
// configuration reads the provider's concurrency-safe current state.
func (b *BasePlugin) currentImexChannels() imex.Channels {
	if b.ImexChannelProvider != nil {
		return b.ImexChannelProvider.Channels()
	}
	return b.ImexChannels
}

// HealthCheckNodeResources implements DevicePluginHealthCheckNodeResourcesInterface.
// It checks this plugin's node extended-resource quantity and, if
// allocatable/capacity drops to zero, sends a restart signal to the manager.
// The send goes through Handler.SendPluginSignal (which recovers), so it does
// not panic on an already-closed channel during shutdown.
func (b *BasePlugin) HealthCheckNodeResources(ctx context.Context, node *v1.Node) {
	if node == nil || b == nil || b.ResourceName == "" {
		return
	}

	resourceKey := v1.ResourceName(b.ResourceName)
	resourceQty, ok := node.Status.Allocatable[resourceKey]
	if !ok {
		resourceQty, ok = node.Status.Capacity[resourceKey]
		if !ok {
			b.Logger.V(4).Info("[NodeResourceCheck] resource not found on node",
				"resource", b.ResourceName, "node", node.Name)
			return
		}
	}

	if resourceQty.Value() > 0 {
		b.zeroStreak = 0
		return
	}

	if b.cooldown > 0 {
		b.cooldown--
		b.Logger.Info("[NodeResourceCheck] node resource zero but in restart cooldown, skip",
			"resource", b.ResourceName, "node", node.Name, "cooldownRemaining", b.cooldown)
		return
	}

	b.zeroStreak++
	if b.zeroStreak < 2 {
		b.Logger.Info("[NodeResourceCheck] node resource zero, waiting for consecutive confirmation",
			"resource", b.ResourceName, "quantity", resourceQty.String(), "node", node.Name,
			"streak", b.zeroStreak)
		return
	}

	b.Logger.Info("[NodeResourceCheck] invalid node resource for consecutive checks, trigger plugin restart",
		"resource", b.ResourceName, "quantity", resourceQty.String(), "node", node.Name)

	if b.Handler == nil || b.PluginName == "" {
		b.Logger.Info("[NodeResourceCheck] handler/plugin name not ready, skip restart",
			"resource", b.ResourceName)
		return
	}

	select {
	case <-ctx.Done():
		return
	default:
	}

	b.Handler.SendPluginSignal(dpftypes.PluginSignal{
		Name:   b.PluginName,
		Action: dpftypes.PluginRestart,
	})
	b.Handler.EmitNodeEvent(v1.EventTypeWarning, "NodeResourceZero",
		fmt.Sprintf("node resource %s stayed 0 for %d consecutive checks; restarting plugin %s",
			b.ResourceName, b.zeroStreak, b.PluginName))
	// After a restart, give kubelet time to re-report: skip the next tick and
	// reset the streak counter.
	b.zeroStreak = 0
	b.cooldown = 1
}
