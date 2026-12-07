/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package imex

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	log "k8s.io/klog/v2"
)

const (
	// ImexChannelDevicePrefix is the host path prefix of IMEX channel device nodes.
	ImexChannelDevicePrefix = "/dev/alixpu-caps-imex-channels"
	// DevicePermission is the default permission used when mounting IMEX
	// channel device nodes.
	DevicePermission = "rw"
)

// Channel describes a discovered IMEX channel device.
type Channel struct {
	ID       string
	Path     string
	HostPath string
}

// Channels is a collection of IMEX channels.
type Channels []*Channel

// GetChannels probes the host for IMEX channel devices matching the given
// channel IDs. When required is true a missing channel is an error; otherwise
// it is skipped with a warning.
func GetChannels(channelIDs []int, required bool) (Channels, error) {
	if len(channelIDs) == 0 {
		return nil, nil
	}

	var channels Channels
	for _, channelID := range channelIDs {
		id := fmt.Sprintf("%d", channelID)
		channelName := "channel" + id
		path := filepath.Join(ImexChannelDevicePrefix, channelName)

		channel := &Channel{
			ID:       id,
			Path:     path,
			HostPath: path,
		}

		if !isCharDevice(path) {
			if required {
				return nil, fmt.Errorf("required IMEX channel %s does not exist at %s", channelName, path)
			}
			log.Warningf("IMEX channel %s not found at %s, skipping", channelName, path)
			continue
		}

		log.Infof("IMEX channel %s discovered at %s", channelName, path)
		channels = append(channels, channel)
	}
	return channels, nil
}

// AssertChannelIDsValid validates a list of IMEX channel IDs. Only an empty
// list or [0] is currently supported, matching the validation rules of the
// upstream k8s-device-plugin.
func AssertChannelIDsValid(ids []int) error {
	switch {
	case len(ids) == 0:
		return nil
	case len(ids) == 1 && ids[0] == 0:
		return nil
	}
	return fmt.Errorf("invalid IMEX channelIDs: must be [] or [0], got %v", ids)
}

// ParseChannelIDs parses a comma-separated string of IMEX channel IDs into a
// slice of integers.
func ParseChannelIDs(s string) ([]int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	parts := strings.Split(s, ",")
	ids := make([]int, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		id, err := strconv.Atoi(p)
		if err != nil {
			return nil, fmt.Errorf("invalid IMEX channel ID %q: %w", p, err)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func isCharDevice(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
