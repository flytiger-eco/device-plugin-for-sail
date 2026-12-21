/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package manage

import (
	"context"
	"sync"
	"testing"

	dpftypes "github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/types"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/imex"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/types"
	"github.com/go-logr/logr"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

type mutableChannelProvider struct {
	mu       sync.RWMutex
	channels imex.Channels
}

func (p *mutableChannelProvider) Channels() imex.Channels {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return append(imex.Channels(nil), p.channels...)
}

func (p *mutableChannelProvider) set(channels imex.Channels) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.channels = channels
}

func TestPPUDevicePluginBuildDevicesTopology(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		plugin := &PPUDevicePlugin{
			EnablePreferredTopology: enabled,
			PPUDeviceMap: map[string]*types.PPUDeviceInfo{
				"ppu-0": {}, "mig-1": {}, "ppu-unknown": {}, "ppu-missing": {},
			},
			Topology: DeviceTopology{"ppu-0": 0, "mig-1": 3, "ppu-unknown": -1},
		}
		devices, err := plugin.BuildDevices([]dpftypes.DeviceID{"mig-1"})
		if err != nil {
			t.Fatal(err)
		}
		if len(devices) != len(plugin.PPUDeviceMap) {
			t.Fatalf("got %d devices, want %d", len(devices), len(plugin.PPUDeviceMap))
		}
		for _, device := range devices {
			wantHealth := pluginapi.Healthy
			if device.ID == "mig-1" {
				wantHealth = pluginapi.Unhealthy
			}
			if device.Health != wantHealth {
				t.Errorf("%s health = %s, want %s", device.ID, device.Health, wantHealth)
			}
			wantNUMA, known := plugin.Topology[device.ID]
			if !known || wantNUMA < 0 {
				if device.Topology != nil {
					t.Errorf("%s topology = %v, want nil", device.ID, device.Topology)
				}
				continue
			}
			if device.Topology == nil || len(device.Topology.Nodes) != 1 || device.Topology.Nodes[0].ID != int64(wantNUMA) {
				t.Errorf("%s topology = %v, want NUMA node %d", device.ID, device.Topology, wantNUMA)
			}
		}
	}
}

func TestPPUDevicePluginAllocateUsesCurrentImexChannels(t *testing.T) {
	channel := &imex.Channel{
		ID:       "0",
		Path:     "/dev/alixpu-caps-imex-channels/channel0",
		HostPath: "/dev/alixpu-caps-imex-channels/channel0",
	}
	provider := &mutableChannelProvider{channels: imex.Channels{channel}}
	plugin := &PPUDevicePlugin{
		BasePlugin: BasePlugin{
			Logger:              logr.Discard(),
			ImexChannelProvider: provider,
			CDIVendor:           "t-head.cn",
		},
		PPUDeviceMap: map[string]*types.PPUDeviceInfo{
			"ppu-0": {DeviceUUID: "ppu-0"},
		},
	}
	req := &pluginapi.ContainerAllocateRequest{DevicesIds: []string{"ppu-0"}}

	legacyResp := &pluginapi.ContainerAllocateResponse{}
	if err := plugin.Allocate(context.Background(), req, legacyResp); err != nil {
		t.Fatalf("legacy Allocate with static mode: %v", err)
	}
	if !hasDevice(legacyResp.Devices, channel.Path) {
		t.Fatalf("static legacy response did not inject IMEX channel: %#v", legacyResp)
	}

	provider.set(nil)
	legacyResp = &pluginapi.ContainerAllocateResponse{}
	if err := plugin.Allocate(context.Background(), req, legacyResp); err != nil {
		t.Fatalf("legacy Allocate with dynamic mode: %v", err)
	}
	if hasDevice(legacyResp.Devices, channel.Path) {
		t.Fatalf("dynamic legacy response still injected IMEX channel: %#v", legacyResp)
	}

	plugin.EnableCDI = true
	provider.set(imex.Channels{channel})
	cdiResp := &pluginapi.ContainerAllocateResponse{}
	if err := plugin.Allocate(context.Background(), req, cdiResp); err != nil {
		t.Fatalf("CDI Allocate with static mode: %v", err)
	}
	if !hasCDIDevice(cdiResp.CdiDevices, imex.CDIQualifiedName(plugin.CDIVendor, channel.ID)) {
		t.Fatalf("static CDI response did not inject IMEX channel: %#v", cdiResp)
	}

	provider.set(nil)
	cdiResp = &pluginapi.ContainerAllocateResponse{}
	if err := plugin.Allocate(context.Background(), req, cdiResp); err != nil {
		t.Fatalf("CDI Allocate with dynamic mode: %v", err)
	}
	if hasCDIDevice(cdiResp.CdiDevices, imex.CDIQualifiedName(plugin.CDIVendor, channel.ID)) {
		t.Fatalf("dynamic CDI response still injected IMEX channel: %#v", cdiResp)
	}
}

func hasDevice(devices []*pluginapi.DeviceSpec, path string) bool {
	for _, device := range devices {
		if device.ContainerPath == path {
			return true
		}
	}
	return false
}

func hasCDIDevice(devices []*pluginapi.CDIDevice, name string) bool {
	for _, device := range devices {
		if device.Name == name {
			return true
		}
	}
	return false
}

// Regression test (CR-1): after device replacement or a driver reset changes
// the device UUIDs, kubelet may re-Allocate an old UUID from its checkpoint.
// An unknown device ID must fail Allocate loudly in BOTH CDI and DeviceSpec
// modes instead of silently starting the container without its device.
func TestPPUDevicePluginAllocateUnknownDeviceID(t *testing.T) {
	known := &types.PPUDeviceInfo{
		DeviceUUID: "ppu-known",
		DevicesMount: []*pluginapi.DeviceSpec{
			{ContainerPath: "/dev/alixpu_ppu0", HostPath: "/dev/alixpu_ppu0", Permissions: "rmw"},
		},
	}
	for _, enableCDI := range []bool{false, true} {
		plugin := &PPUDevicePlugin{
			BasePlugin: BasePlugin{
				Logger:    logr.Discard(),
				EnableCDI: enableCDI,
				CDIVendor: "t-head.cn",
			},
			PPUDeviceMap: map[string]*types.PPUDeviceInfo{"ppu-known": known},
		}
		for _, ids := range [][]string{{"ppu-stale"}, {"ppu-known", "ppu-stale"}} {
			req := &pluginapi.ContainerAllocateRequest{DevicesIds: ids}
			resp := &pluginapi.ContainerAllocateResponse{}
			if err := plugin.Allocate(context.Background(), req, resp); err == nil {
				t.Fatalf("Allocate(%v, cdi=%v): want error for unknown ID, got nil (resp=%#v)",
					ids, enableCDI, resp)
			}
		}

		// A known ID must still allocate successfully in both modes.
		req := &pluginapi.ContainerAllocateRequest{DevicesIds: []string{"ppu-known"}}
		resp := &pluginapi.ContainerAllocateResponse{}
		if err := plugin.Allocate(context.Background(), req, resp); err != nil {
			t.Fatalf("Allocate(known, cdi=%v): unexpected error: %v", enableCDI, err)
		}
		if enableCDI {
			if !hasCDIDevice(resp.CdiDevices, "t-head.cn/ppu=ppu-known") {
				t.Fatalf("CDI response missing known device: %#v", resp)
			}
		} else if !hasDevice(resp.Devices, "/dev/alixpu_ppu0") {
			t.Fatalf("DeviceSpec response missing known device mount: %#v", resp)
		}
	}
}
