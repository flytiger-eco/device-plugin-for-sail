/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package utils

import (
	"fmt"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/hgml"
)

// GetPPUDeviceCount returns the number of PPU devices reported by hgml.
func GetPPUDeviceCount() (int, error) {
	count, ret := hgml.DeviceGetCount()
	if ret != hgml.Success {
		return 0, fmt.Errorf("failed to get ppu device count by hgml: %v", ret)
	}

	return count, nil
}
