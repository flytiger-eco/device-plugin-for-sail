/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package manage

import (
	"strings"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/imex"
	"github.com/go-logr/logr"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

// injectImexChannels injects IMEX channel device nodes into the Allocate response
// (non-CDI mode). The PPU communication stack auto-detects IMEX channels from these
// device nodes (/dev/alixpu-caps-imex-channels); no environment variable is needed.
// In CDI mode, channels are injected as CDI references by cdi.BuildCDIAllocateResponse.
func injectImexChannels(logger logr.Logger, channels imex.Channels, resp *pluginapi.ContainerAllocateResponse) {
	if len(channels) == 0 {
		logger.Info("[IMEX] mount: not mounted in this Allocate response (no active channels)")
		return
	}

	channelIDs := make([]string, 0, len(channels))
	for _, ch := range channels {
		resp.Devices = append(resp.Devices, &pluginapi.DeviceSpec{
			ContainerPath: ch.Path,
			HostPath:      ch.HostPath,
			Permissions:   imex.DevicePermission,
		})
		channelIDs = append(channelIDs, ch.ID)
	}

	logger.Info("[IMEX] mount: mounted in this Allocate response (DeviceSpec)",
		"channels", strings.Join(channelIDs, ","))
}
