/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package utils

import (
	"testing"

	"github.com/flytiger-eco/go-hgml/abi"
	"github.com/flytiger-eco/go-hgml/hgmtest"
)

func TestGetPPUDeviceCount(t *testing.T) {
	lib := hgmtest.NewLibrary()
	lib.DeviceGetCountFunc = func() (int, abi.Status) { return 8, abi.OK }
	count, err := GetPPUDeviceCount(lib)
	if err != nil || count != 8 {
		t.Fatalf("count = %d, err = %v, want 8 / nil", count, err)
	}
}

func TestGetPPUDeviceCountError(t *testing.T) {
	lib := hgmtest.NewLibrary()
	lib.DeviceGetCountFunc = func() (int, abi.Status) { return 0, abi.DeviceLost }
	if _, err := GetPPUDeviceCount(lib); err == nil {
		t.Fatal("a non-OK device count must return an error")
	}
}
