/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

// Package main is the entry point of the SAIL PPU device plugin: it runs the
// root command and exits with a non-zero status on failure.
package main

import (
	"os"

	"github.com/flytiger-eco/device-plugin-for-sail/cmd/command"
	_ "github.com/flytiger-eco/device-plugin-for-sail/pkg/manage"
	"k8s.io/klog/v2"
)

func main() {
	if err := command.NewCommand().Execute(); err != nil {
		klog.Errorf("err: %v", err)
		os.Exit(2)
	}
}
