/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package handler

import (
	"errors"
	"fmt"
	"os"
	"strconv"

	log "k8s.io/klog/v2"
)

// Config holds the runtime configuration shared by all plugins. It is
// assembled programmatically (see cmd/command): CLI flags are registered on
// the root command there, so this type must not grow a second flag surface
// (registering the same flag names twice panics pflag).
type Config struct {
	NodeResourceHealthCheck         bool
	NodeResourceHealthCheckInterval int
	NodeName                        string
	Plugins                         []string
}

// Complete applies environment-variable overrides and defaults.
func (c *Config) Complete() error {
	// NODE_RESOURCE_HEALTH_CHECK is an explicit switch: "true"/"false" take
	// effect directly; when unset the check defaults to enabled. Config is
	// built without any flag registration, so defaults must be applied here
	// rather than relying on flag defaults. Existing clusters can opt out
	// with "false".
	switch os.Getenv("NODE_RESOURCE_HEALTH_CHECK") {
	case "true":
		c.NodeResourceHealthCheck = true
	case "false":
		c.NodeResourceHealthCheck = false
	default:
		c.NodeResourceHealthCheck = true
	}
	if c.NodeResourceHealthCheckInterval == 0 {
		if os.Getenv("NODE_RESOURCE_CHECK_INTERVAL") != "" {
			parseInt, err := strconv.Atoi(os.Getenv("NODE_RESOURCE_CHECK_INTERVAL"))
			if err != nil {
				return fmt.Errorf("failed to parse node resource check interval: %w", err)
			}
			c.NodeResourceHealthCheckInterval = parseInt
		} else {
			// 10 minutes: same period as the IMEX label resync, balancing
			// self-healing latency against apiserver load.
			c.NodeResourceHealthCheckInterval = 600
		}
	}
	if c.NodeName == "" {
		c.NodeName = os.Getenv("NODE_NAME")
	}
	// Legacy manual deployments may not set NODE_NAME: degrade by disabling
	// the health check instead of letting Validate crash the process at
	// startup.
	if c.NodeResourceHealthCheck && c.NodeName == "" {
		log.Warningf("node resource health check disabled: NODE_NAME is not set")
		c.NodeResourceHealthCheck = false
	}
	return nil
}

// Validate checks that the configuration is usable.
func (c *Config) Validate() error {
	if len(c.Plugins) == 0 {
		return errors.New("plugins is required")
	}

	if c.NodeResourceHealthCheck {
		if c.NodeName == "" {
			return errors.New("node name is required")
		}
		if c.NodeResourceHealthCheckInterval < 180 {
			return errors.New("node resource check interval must be at least 180")
		}
	}

	return nil
}
