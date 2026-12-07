/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package handler

import (
	"testing"
)

// completeConfig mirrors the production assembly: build a Config and call
// Complete directly. Config carries no flag surface (the root command in
// cmd/command owns CLI flags), so defaults must be applied in Complete;
// this helper keeps the tests from relying on flag-registration defaults.
func completeConfig(t *testing.T) *Config {
	t.Helper()
	c := &Config{Plugins: []string{"ppu"}}
	if err := c.Complete(); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	return c
}

func TestConfigNodeResourceHealthCheckDefaults(t *testing.T) {
	t.Setenv("NODE_NAME", "node-1")
	t.Setenv("NODE_RESOURCE_HEALTH_CHECK", "")
	t.Setenv("NODE_RESOURCE_CHECK_INTERVAL", "")

	c := completeConfig(t)
	if !c.NodeResourceHealthCheck {
		t.Fatal("node resource health check should default to enabled without any env/flag")
	}
	if c.NodeResourceHealthCheckInterval != 600 {
		t.Fatalf("interval = %d, want 600", c.NodeResourceHealthCheckInterval)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestConfigNodeResourceHealthCheckEnvOptOut(t *testing.T) {
	t.Setenv("NODE_NAME", "node-1")
	t.Setenv("NODE_RESOURCE_HEALTH_CHECK", "false")

	c := completeConfig(t)
	if c.NodeResourceHealthCheck {
		t.Fatal("NODE_RESOURCE_HEALTH_CHECK=false must disable the check")
	}
}

func TestConfigNodeResourceHealthCheckDegradesWithoutNodeName(t *testing.T) {
	t.Setenv("NODE_NAME", "")
	t.Setenv("NODE_RESOURCE_HEALTH_CHECK", "")

	c := completeConfig(t)
	if c.NodeResourceHealthCheck {
		t.Fatal("health check must degrade to disabled when NODE_NAME is missing")
	}
	c.Plugins = []string{"ppu"}
	if err := c.Validate(); err != nil {
		t.Fatalf("Validate must pass after degradation: %v", err)
	}
}
