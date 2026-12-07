/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

// Package types defines the shared identifiers and signal types exchanged
// between the device plugin framework and its plugins.
package types

// Empty is a zero-size signal payload.
type Empty struct{}

// DeviceID identifies a single device as reported to the kubelet.
type DeviceID string

// PluginName is the registered name of a device plugin.
type PluginName string

// Signals carries the process-wide stop signal and per-plugin lifecycle
// signals.
type Signals struct {
	StopSignal   chan Empty
	PluginSignal chan PluginSignal
}

// PluginAction is the lifecycle action requested for a plugin.
type PluginAction string

// Lifecycle actions that can be requested on a plugin via PluginSignal.
const (
	// PluginStop requests stopping the plugin.
	PluginStop PluginAction = "stop"
	// PluginStart requests starting the plugin.
	PluginStart PluginAction = "start"
	// PluginRestart requests restarting the plugin.
	PluginRestart PluginAction = "restart"
)

// PluginSignal requests a lifecycle action on a named plugin.
type PluginSignal struct {
	Name   PluginName
	Action PluginAction
}
