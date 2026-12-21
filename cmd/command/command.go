/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

// Package command wires the device-plugin-for-sail entrypoint: device discovery,
// IMEX channel resolution, CDI spec generation, and plugin registration.
package command

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	ppucdi "github.com/flytiger-eco/device-plugin-for-sail/pkg/cdi"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/cdifile"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/framework"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/handler"
	dpftypes "github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/types"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/imex"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/manage"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/types"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/utils"
	"github.com/spf13/cobra"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	log "k8s.io/klog/v2"
)

var (
	imexChannelIDs string
	imexRequired   bool
	enableCDI      bool
	cdiVendor      string
	// enablePreferredTopology enables scheduler-free, topology-aware allocation
	// through the kubelet GetPreferredAllocation API.
	enablePreferredTopology bool
	// resourceSuffix is appended to the resource name, socket, plugin name and
	// CDI vendor so a canary build can coexist with the production plugin on the
	// same node (including the shared /var/run/cdi spec directory).
	resourceSuffix string
)

// NewCommand builds the root cobra command for the device plugin.
func NewCommand() *cobra.Command {
	enablePreferredTopology = os.Getenv("ENABLE_PREFERRED_TOPOLOGY") == "true"
	resourceSuffix = os.Getenv("RESOURCE_SUFFIX")

	var command = &cobra.Command{
		Use:   types.DevicePluginName,
		Short: fmt.Sprintf("%v is a Kubernetes device plugin for T-Head PPU accelerators", types.DevicePluginName),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := validateResourceSuffix(resourceSuffix); err != nil {
				return err
			}
			// Scope the CDI vendor by the resource suffix before any spec
			// generation, IMEX watch or plugin registration reads it: spec
			// filenames and Allocate's qualified names are vendor-derived, so a
			// canary must never write or empty-set-remove production spec files.
			cdiVendor = scopedCDIVendor(cdiVendor, resourceSuffix)
			if err := cdifile.ValidateVendor(cdiVendor); err != nil {
				return fmt.Errorf("invalid CDI vendor (check CDI_VENDOR / RESOURCE_SUFFIX): %w", err)
			}

			manager := framework.GetManager()
			ppuDeviceInfos, err := utils.BuildPPUDeviceInfo()
			log.Infof("PPU Device info: %v", ppuDeviceInfos)
			if err != nil {
				return err
			}

			// The clientset is used for node health checks, IMEX label detection
			// and preferred-allocation topology data.
			restConfig, err := rest.InClusterConfig()
			if err != nil {
				return fmt.Errorf("failed to get in-cluster config: %w", err)
			}
			clientset, err := kubernetes.NewForConfig(restConfig)
			if err != nil {
				return fmt.Errorf("failed to create kubernetes clientset: %w", err)
			}

			imexChannels, err := resolveIMEXChannels(cmd.Context(), clientset)
			if err != nil {
				return err
			}

			if enableCDI {
				if err := generateCDISpecs(ppuDeviceInfos, imexChannels); err != nil {
					return err
				}
			}

			// Label-managed IMEX stays live for the process lifetime. Explicit
			// channel IDs keep their higher-priority static behavior. The watch
			// context is tied to RunE so it is cancelled on shutdown.
			var imexChannelProvider imex.ChannelProvider
			if imexChannelIDs == "" {
				if nodeName := os.Getenv("NODE_NAME"); nodeName != "" {
					var syncChannels imex.SyncChannelsFunc
					if enableCDI {
						syncChannels = func(channels imex.Channels) error {
							return imex.GenerateImexCDISpec(channels, cdiVendor, ppucdi.CDIPath)
						}
					}
					provider := imex.NewNodeLabelChannelProvider(clientset, nodeName, imexChannels, syncChannels)
					imexChannelProvider = provider
					watchCtx, stopWatch := context.WithCancel(cmd.Context())
					defer stopWatch()
					go provider.Run(watchCtx)
				}
			}

			// Load the partition table and local PPU model for preferred allocation.
			// Best-effort: if either is missing, partition selection is unavailable
			// and GetPreferredAllocation falls back to NUMA grouping.
			var partitionTable manage.PartitionTable
			var ppuModel string
			if enablePreferredTopology {
				partitionTable = loadPartitionTable(clientset)
				ppuModel = detectPPUModel(clientset, os.Getenv("NODE_NAME"))
				log.Infof("[PreferredTopo] partition table loaded=%v model=%q", partitionTable != nil, ppuModel)
			}

			pluginNames, err := registerPlugins(manager, ppuDeviceInfos, imexChannels, imexChannelProvider, partitionTable, ppuModel)
			if err != nil {
				return err
			}

			cfg := &handler.Config{Plugins: pluginNames}
			if err := cfg.Complete(); err != nil {
				return fmt.Errorf("failed to complete handler config: %w", err)
			}
			if err := cfg.Validate(); err != nil {
				return fmt.Errorf("invalid handler config: %w", err)
			}
			h, err := handler.NewHandler(handler.WithConfig(cfg), handler.WithClientSet(clientset))
			if err != nil {
				return fmt.Errorf("failed to create handler: %w", err)
			}
			if err := manager.Init(h); err != nil {
				log.Errorf("failed to initialize device plugin manager: %v", err)
				return err
			}
			if err := manager.Start(); err != nil {
				log.Errorf("failed to start device plugin manager: %v", err)
				return err
			}
			return nil
		},
	}
	command.Flags().StringVar(&imexChannelIDs, "imex-channel-ids", os.Getenv("IMEX_CHANNEL_IDS"),
		"Comma-separated IMEX channel IDs to inject (e.g. '0')")
	command.Flags().BoolVar(&imexRequired, "imex-required", os.Getenv("IMEX_REQUIRED") == "true" || os.Getenv("HYPER_LINK_REQUIRED") == "true",
		"Whether IMEX channels must exist at startup")
	command.Flags().BoolVar(&enableCDI, "enable-cdi", os.Getenv("ENABLE_CDI") == "true",
		"Enable CDI (Container Device Interface) mode for device injection")
	command.Flags().StringVar(&cdiVendor, "cdi-vendor", getEnvOrDefault("CDI_VENDOR", ppucdi.DefaultVendor),
		"CDI vendor name (the resource suffix is appended for canary isolation)")
	command.Flags().BoolVar(&enablePreferredTopology, "enable-preferred-topology", enablePreferredTopology,
		"Enable scheduler-free topology-aware allocation via GetPreferredAllocation")
	command.Flags().StringVar(&resourceSuffix, "resource-suffix", resourceSuffix,
		"Suffix appended to resource name/socket for canary coexistence (e.g. '-pref')")
	command.Flags().SortFlags = false
	return command
}

// resolveIMEXChannels resolves IMEX channels in priority order:
//  1. Explicit --imex-channel-ids / IMEX_CHANNEL_IDS (static; an unparseable
//     config or missing required channels fail startup).
//  2. Node label t-head.cn/hypernode-link.deploy_mode=static enables
//     channel 0 (required); startup detection retries within a wall-clock budget
//     and degrades to no-IMEX on exhaustion, self-healing via the label watch.
//  3. No IMEX.
func resolveIMEXChannels(ctx context.Context, clientset kubernetes.Interface) (imex.Channels, error) {
	var channels imex.Channels
	if imexChannelIDs != "" {
		channelIDs, imexReq, err := resolveExplicitImexConfig(imexChannelIDs, imexRequired)
		if err != nil {
			return nil, err
		}
		if len(channelIDs) > 0 {
			if err := imex.AssertChannelIDsValid(channelIDs); err != nil {
				return nil, err
			}
			var err error
			channels, err = imex.GetChannels(channelIDs, imexReq)
			if err != nil {
				return nil, fmt.Errorf("failed to discover IMEX channels: %w", err)
			}
		}
	} else {
		channels = detectNodeLabelImexChannels(ctx, clientset)
	}
	imexSource := "node-label"
	if imexChannelIDs != "" {
		imexSource = "explicit-config"
	}
	log.Infof("[IMEX] discovery: source=%s enabled=%v channelCount=%d",
		imexSource, len(channels) > 0, len(channels))
	return channels, nil
}

// generateCDISpecs writes the PPU and IMEX CDI spec files once at startup, from the
// same discovery snapshot that registerPlugins turns into the kubelet device inventory.
// Keeping both at startup guarantees spec and inventory stay consistent; runtime PPU
// device changes require a process restart. The IMEX spec is additionally kept live
// by the node-label watch.
func generateCDISpecs(ppuDeviceInfos map[string][]*types.PPUDeviceInfo, imexChannels imex.Channels) error {
	allDevices := make(map[string]*types.PPUDeviceInfo)
	for _, infos := range ppuDeviceInfos {
		for _, info := range infos {
			allDevices[info.DeviceUUID] = info
		}
	}
	if err := ppucdi.GeneratePPUCDISpec(cdiVendor, ppucdi.CDIPath, allDevices); err != nil {
		return fmt.Errorf("failed to generate PPU CDI spec: %w", err)
	}
	if err := imex.GenerateImexCDISpec(imexChannels, cdiVendor, ppucdi.CDIPath); err != nil {
		return fmt.Errorf("failed to generate IMEX CDI spec: %w", err)
	}
	return nil
}

// registerPlugins registers one device plugin per discovered resource type and
// returns the registered plugin names.
func registerPlugins(manager *framework.Manager, ppuDeviceInfos map[string][]*types.PPUDeviceInfo, imexChannels imex.Channels, imexChannelProvider imex.ChannelProvider, partitionTable manage.PartitionTable, ppuModel string) ([]string, error) {
	pluginNames := []string{}
	physicalTopology := utils.BuildDeviceNumaTopology()
	for resourceType, ppuDeviceInfo := range ppuDeviceInfos {
		resourceName := strings.TrimSpace(resourceType)
		if resourceType != types.PPUDeviceType {
			resourceName = fmt.Sprintf("ppu-%s", resourceName)
		}
		resourceName += resourceSuffix

		ppuDeviceMap := make(map[string]*types.PPUDeviceInfo)
		log.Infof("resource %s, length %d", resourceName, len(ppuDeviceInfo))
		for _, deviceInfo := range ppuDeviceInfo {
			ppuDeviceMap[deviceInfo.DeviceUUID] = deviceInfo
		}

		// Map the physical NUMA snapshot to advertised UUIDs, including MIG
		// instances that share their parent PPU's NUMA node.
		topo := advertisedDeviceTopology(ppuDeviceInfo, physicalTopology)
		log.Infof("[PreferredTopo] resource=%s enabled=%v topology=%v",
			resourceName, enablePreferredTopology, topo)

		// Partition selection applies only to whole-device resources: MIG
		// PPUDeviceIndex values are not unique, so a minor<->UUID bijection is
		// impossible and those resources fall back to NUMA.
		var partitions manage.PartitionsByCount
		var uuidToIndex map[string]int
		var indexToUUID map[int]string
		if enablePreferredTopology && resourceType == types.PPUDeviceType && partitionTable != nil {
			partitions, _ = partitionTable.LookupModel(ppuModel)
			uuidToIndex = make(map[string]int, len(ppuDeviceInfo))
			indexToUUID = make(map[int]string, len(ppuDeviceInfo))
			for _, di := range ppuDeviceInfo {
				uuidToIndex[di.DeviceUUID] = di.PPUDeviceIndex
				indexToUUID[di.PPUDeviceIndex] = di.DeviceUUID
			}
		}

		pluginName := dpftypes.PluginName(fmt.Sprintf("%s-device-plugin", resourceName))
		fullResourceName := fmt.Sprintf("%s/%s", types.ResourcePrefix, resourceName)
		socketFile := fmt.Sprintf("%s.sock", resourceName)

		p := &manage.PPUDevicePlugin{
			BasePlugin: manage.BasePlugin{
				PluginName:          pluginName,
				ResourceName:        fullResourceName,
				ImexChannels:        imexChannels,
				ImexChannelProvider: imexChannelProvider,
				EnableCDI:           enableCDI,
				CDIVendor:           cdiVendor,
			},
			PPUDeviceMap:            ppuDeviceMap,
			EnablePreferredTopology: enablePreferredTopology,
			Topology:                topo,
			Model:                   ppuModel,
			Partitions:              partitions,
			UUIDToIndex:             uuidToIndex,
			IndexToUUID:             indexToUUID,
		}

		if err := framework.NewPlugin(p, manager,
			framework.WithDevicePluginName(pluginName),
			framework.WithDevicePluginResourceName(fullResourceName),
			framework.WithDevicePluginSocketFile(socketFile),
		); err != nil {
			return nil, fmt.Errorf("failed to register plugin %s: %w", pluginName, err)
		}
		pluginNames = append(pluginNames, string(pluginName))
	}
	return pluginNames, nil
}

// advertisedDeviceTopology maps whole-card and MIG UUIDs to their physical PPU's NUMA node.
func advertisedDeviceTopology(devices []*types.PPUDeviceInfo, physicalTopology map[string]int) manage.DeviceTopology {
	topology := make(manage.DeviceTopology, len(devices))
	for _, device := range devices {
		if numaNode, ok := physicalTopology[device.PPUDeviceUUID]; ok {
			topology[device.DeviceUUID] = numaNode
		}
	}
	return topology
}

// Startup IMEX label detection budget. It must stay below the liveness probe
// budget (initialDelaySeconds 30 + periodSeconds 30 x failureThreshold 3) so a
// momentarily unreachable API server does not push the plugin into CrashLoop.
// Declared as var (not const) so tests can shrink it.
var (
	nodeDetectAttempts = 12
	nodeDetectInterval = 5 * time.Second
	nodeDetectBudget   = 60 * time.Second
)

// imexDiscover is the injection point for channel discovery; production uses
// imex.GetChannels, tests may replace it to avoid depending on /dev devices.
var imexDiscover = imex.GetChannels

// resolveExplicitImexConfig parses the explicit flag/env IMEX config (priority 1).
// An unparseable explicit config is an operator error and fails startup: silently
// continuing with no IMEX would drop the requested channels regardless of the
// required flag, which only governs whether the channel devices must exist.
func resolveExplicitImexConfig(manualChannelIDs string, manualRequired bool) ([]int, bool, error) {
	ids, err := imex.ParseChannelIDs(manualChannelIDs)
	if err != nil {
		return nil, false, fmt.Errorf("invalid IMEX channel IDs %q: %w", manualChannelIDs, err)
	}
	log.Infof("IMEX channel IDs from config: %v, required: %v", ids, manualRequired)
	return ids, manualRequired, nil
}

// detectNodeLabelImexChannels runs the node-label path (priority 2) at startup:
// it retries "GET local node + check label + discover channel device" on a fixed
// cadence within a wall-clock budget. On exhaustion or a non-transient error it
// returns nil (no IMEX) and startup continues; the NodeLabelChannelProvider
// watch/resync self-heals later.
func detectNodeLabelImexChannels(ctx context.Context, clientset kubernetes.Interface) imex.Channels {
	nodeName := os.Getenv("NODE_NAME")
	if nodeName == "" || clientset == nil {
		return nil
	}
	deadline := time.Now().Add(nodeDetectBudget)
	for attempt := 1; attempt <= nodeDetectAttempts; attempt++ {
		remaining := time.Until(deadline)
		if attempt > 1 && remaining <= 0 {
			break // wall-clock budget exhausted
		}
		// Cap each GET timeout by the remaining budget so total time is bounded.
		getTimeout := nodeDetectInterval
		if remaining < getTimeout {
			getTimeout = remaining
		}
		if getTimeout <= 0 {
			break
		}

		getCtx, cancel := context.WithTimeout(ctx, getTimeout)
		node, err := clientset.CoreV1().Nodes().Get(getCtx, nodeName, metav1.GetOptions{})
		cancel()
		switch {
		case err == nil:
			if node.Labels[imex.DeployModeLabelKey] != imex.StaticDeployMode {
				// A non-static label is a definitive answer; later label changes
				// are handled by the provider.
				return nil
			}
			channels, chErr := imexDiscover([]int{0}, true)
			if chErr == nil {
				log.Infof("node label %s=static detected, enabling IMEX channel 0 (required=true)", imex.DeployModeLabelKey)
				return channels
			}
			log.Warningf("IMEX channel 0 not ready (attempt %d/%d): %v", attempt, nodeDetectAttempts, chErr)
		case apierrors.IsNotFound(err) || apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err):
			// Non-transient errors (wrong NODE_NAME, missing RBAC) make retries
			// pointless; degrade now and let the provider self-heal label issues.
			log.Warningf("skip IMEX label detection retries for node %s, non-transient error: %v", nodeName, err)
			return nil
		default:
			log.Warningf("failed to get node %s for IMEX label detection (attempt %d/%d): %v",
				nodeName, attempt, nodeDetectAttempts, err)
		}

		// Wait one cadence without exceeding the budget; honor ctx cancellation.
		remaining = time.Until(deadline)
		if remaining <= 0 {
			break
		}
		wait := nodeDetectInterval
		if remaining < wait {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			log.Warningf("IMEX label detection cancelled before completion")
			return nil
		case <-timer.C:
		}
	}

	log.Warningf("IMEX label detection for node %s incomplete after %d attempts / %v budget; "+
		"continuing without IMEX, node label watch will self-heal once reachable",
		nodeName, nodeDetectAttempts, nodeDetectBudget)
	return nil
}

func getEnvOrDefault(key, defaultValue string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultValue
}

// scopedCDIVendor scopes the CDI vendor by the resource suffix. CDI spec
// filenames (vendor_class.json) and qualified device names are vendor-derived,
// so two plugins sharing /var/run/cdi (production + canary) must use distinct
// vendors: otherwise the last writer clobbers the other's spec, and a canary
// discovering zero devices would delete the production spec.
func scopedCDIVendor(vendor, suffix string) string {
	return vendor + suffix
}

// resourceSuffixRE allows the characters valid in both Kubernetes extended
// resource names and CDI vendors (the suffix is appended to both). A leading
// dash is fine ("-canary"); path separators are not.
var resourceSuffixRE = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// validateResourceSuffix rejects suffixes that would corrupt resource names or
// spec file names before any registration or file operation happens.
func validateResourceSuffix(suffix string) error {
	if suffix != "" && !resourceSuffixRE.MatchString(suffix) {
		return fmt.Errorf("invalid RESOURCE_SUFFIX %q: contain only alphanumerics, dots, dashes or underscores", suffix)
	}
	return nil
}

// loadPartitionTable reads DeviceManagerConf from the kube-system/ppu-topology-config
// ConfigMap and parses it into a partition table. Any failure returns nil, which
// disables partition selection and falls back to NUMA grouping.
func loadPartitionTable(clientset kubernetes.Interface) manage.PartitionTable {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cm, err := clientset.CoreV1().ConfigMaps("kube-system").Get(ctx, "ppu-topology-config", metav1.GetOptions{})
	if err != nil {
		log.Warningf("[PreferredTopo] failed to get ppu-topology-config: %v; partition selection disabled", err)
		return nil
	}
	data, ok := cm.Data["DeviceManagerConf"]
	if !ok {
		log.Warningf("[PreferredTopo] ppu-topology-config has no DeviceManagerConf; partition selection disabled")
		return nil
	}
	table, err := manage.ParsePartitionTable([]byte(data))
	if err != nil {
		log.Warningf("[PreferredTopo] %v; partition selection disabled", err)
		return nil
	}
	return table
}

// detectPPUModel reads the local node label t-head.cn/ppu_name as the
// PPU model; it returns "" on failure.
func detectPPUModel(clientset kubernetes.Interface, nodeName string) string {
	if nodeName == "" || clientset == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	node, err := clientset.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
	if err != nil {
		log.Warningf("[PreferredTopo] failed to get node %s for model: %v", nodeName, err)
		return ""
	}
	return node.Labels["t-head.cn/ppu_name"]
}
