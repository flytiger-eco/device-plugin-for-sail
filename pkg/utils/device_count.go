/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package utils

import (
	"fmt"

	"github.com/flytiger-eco/go-hgml/abi"
)

// GetPPUDeviceCount returns the number of PPU devices reported by HGML through
// the go-hgml raw interface. lib must be non-nil.
func GetPPUDeviceCount(lib abi.Interface) (int, error) {
	count, ret := lib.DeviceGetCount()
	if ret != abi.OK {
		return 0, fmt.Errorf("failed to get ppu device count by hgml: %v", ret)
	}

	return count, nil
}
