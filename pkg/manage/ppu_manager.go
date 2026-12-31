/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package manage

import (
	"context"
	"fmt"
	"strings"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/cdi"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/handler"
	dpftypes "github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/types"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/types"
	"github.com/go-logr/logr"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

// PPUDevicePlugin is the standard-mode plugin: it registers each PPU (or each
// MIG slice) as a separate extended resource (t-head.cn/ppu or
// t-head.cn/ppu-{mig_spec}) and mounts device files on Allocate. Common
// fields and behavior are reused from BasePlugin.
type PPUDevicePlugin struct {
	BasePlugin
	// PPUDeviceMap is the startup discovery snapshot (UUID -> device info). It is
	// immutable after registerPlugins builds it, so BuildDevices/Allocate read it
	// without locking. A runtime refresh would have to synchronize it and regenerate
	// the CDI spec from the same snapshot.
	PPUDeviceMap map[string]*types.PPUDeviceInfo
	// EnablePreferredTopology, when set, declares GetPreferredAllocationAvailable
	// at registration so GetPreferredAllocation performs scheduler-less local
	// topology-aware allocation (see preferred_allocation.go).
	EnablePreferredTopology bool
	// Topology maps advertised device UUIDs to NUMA nodes, read-only for
	// BuildDevices and GetPreferredAllocation.
	Topology DeviceTopology
	// Optional partition-table clique selection: Partitions maps card count ->
	// partition list for this model; UUIDToIndex/IndexToUUID convert between
	// device UUID and partition minor (= device index). When the table is missing
	// or no partition fits, selection falls back to Topology (NUMA).
	Model       string
	Partitions  PartitionsByCount
	UUIDToIndex map[string]int
	IndexToUUID map[int]string
}

// Init implements DevicePluginInitInterface.
func (t *PPUDevicePlugin) Init(h *handler.Handler, logger logr.Logger) error {
	t.initBase(h, logger)
	return nil
}

// BuildDevices implements DevicePluginBuildDevicesInterface.
func (t *PPUDevicePlugin) BuildDevices(unhealthyDevices []dpftypes.DeviceID) ([]*pluginapi.Device, error) {
	ppuDevices := make([]*pluginapi.Device, 0, len(t.PPUDeviceMap))
	unhealthySet := make(map[dpftypes.DeviceID]bool, len(unhealthyDevices))
	for _, id := range unhealthyDevices {
		unhealthySet[id] = true
	}

	for deviceUUID := range t.PPUDeviceMap {
		health := pluginapi.Healthy
		if unhealthySet[dpftypes.DeviceID(deviceUUID)] {
			health = pluginapi.Unhealthy
		}
		device := &pluginapi.Device{
			ID:     deviceUUID,
			Health: health,
		}
		if numaNode := t.Topology.numaOf(deviceUUID); numaNode >= 0 {
			device.Topology = &pluginapi.TopologyInfo{
				Nodes: []*pluginapi.NUMANode{{ID: int64(numaNode)}},
			}
		}
		ppuDevices = append(ppuDevices, device)
	}
	return ppuDevices, nil
}

// Allocate implements DevicePluginAllocateInterface.
func (t *PPUDevicePlugin) Allocate(_ context.Context, req *pluginapi.ContainerAllocateRequest, resp *pluginapi.ContainerAllocateResponse) error {
	deviceIDs := req.DevicesIds

	// Reject unknown IDs in both CDI and DeviceSpec modes before touching the
	// response. kubelet can re-Allocate a stale UUID from its checkpoint after
	// device replacement or a driver reset; failing admission loudly is safer
	// than starting the container without its device.
	for _, id := range deviceIDs {
		if _, ok := t.PPUDeviceMap[id]; !ok {
			return fmt.Errorf("unknown PPU device ID %q: not in the device discovery snapshot (stale kubelet checkpoint?)", id)
		}
	}

	if resp.Envs == nil {
		resp.Envs = make(map[string]string)
	}
	imexChannels := t.currentImexChannels()

	if t.EnableCDI {
		cdi.BuildCDIAllocateResponse(t.CDIVendor, deviceIDs, imexChannels, resp)
	} else {
		if resp.Devices == nil {
			resp.Devices = make([]*pluginapi.DeviceSpec, 0)
		}
		resp.Devices = append(resp.Devices, t.DefaultDevices...)
		for _, id := range deviceIDs {
			resp.Devices = append(resp.Devices, t.PPUDeviceMap[id].DevicesMount...)
		}
		injectImexChannels(t.Logger, imexChannels, resp)
	}

	t.Logger.Info("allocate device", "uuids", strings.Join(deviceIDs, ","), "cdi", t.EnableCDI)

	return nil
}
