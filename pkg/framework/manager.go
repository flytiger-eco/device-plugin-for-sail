/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

// Package framework provides a generic device plugin runtime: a Manager
// singleton drives per-plugin gRPC stubs, registers them with the kubelet,
// restarts plugins on file events (such as kubelet socket re-creation), and
// runs a node resource health check that lets plugins self-heal when their
// advertised allocatable drops to zero.
package framework

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/handler"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/log"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/types"
	"github.com/go-logr/logr"
	"github.com/spf13/cobra"

	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

const (
	// PluginManagerRootDir is the runtime directory for plugin-manager
	// artifacts such as core dump files.
	PluginManagerRootDir = "/etc/plugin-manager"
	// DefaultDelayStartDuration is the delay applied before a plugin is
	// restarted after a restart signal or file event.
	DefaultDelayStartDuration = 3 * time.Second
)

var once sync.Once
var _m *Manager

// GetManager returns the process-wide Manager singleton, creating it on
// first use.
func GetManager() *Manager {
	once.Do(func() {
		_m = NewManager()
	})
	return _m
}

// Manager is the device plugin manager. It owns the registered plugin stubs
// and drives their lifecycle (init, start, restart, stop) from a single
// event loop.
type Manager struct {
	logger             logr.Logger
	stubs              map[types.PluginName]Stub
	handler            *handler.Handler
	inited             bool
	stopped            bool
	lock               *sync.Mutex
	fileWatcherManager *FileWatcherManager
	// stopCtx is the Manager-level lifecycle context driving background
	// goroutines such as the node resource health check. It is independent
	// of each stub's stopCh so that canceling stub.stopCh on a plugin
	// restart does not kill goroutines meant to survive restarts.
	stopCtx    context.Context
	stopCancel context.CancelFunc
}

// NewManager creates and returns a new Manager instance.
func NewManager() *Manager {
	logger := log.GetLogger().WithValues("module", "manager")
	return &Manager{
		logger:             logger,
		stubs:              make(map[types.PluginName]Stub),
		lock:               new(sync.Mutex),
		fileWatcherManager: NewFileWatcherManager(logger),
	}
}

func (m *Manager) register(stub Stub) {
	m.lock.Lock()
	defer m.lock.Unlock()
	name := stub.Name()
	m.stubs[name] = stub
	m.logger.V(3).Info("successfully registered plugin", "plugin", name)
}

// AddCmdOptions lets every registered plugin add its command-line flags to c.
func (m *Manager) AddCmdOptions(c *cobra.Command) {
	m.lock.Lock()
	defer m.lock.Unlock()
	for _, stub := range m.stubs {
		stub.AddCmdOptions(c)
	}
	m.logger.V(4).Info("add all cmd options")
}

// ValidateCmdOptions validates the command-line flags of every registered plugin.
func (m *Manager) ValidateCmdOptions() error {
	m.lock.Lock()
	defer m.lock.Unlock()
	for name, stub := range m.stubs {
		if err := stub.ValidateCmdOptions(); err != nil {
			return fmt.Errorf("failed to validate cmd options for plugin(%v): %w", name, err)
		}
	}
	m.logger.V(4).Info("succeeded to validate cmd options")
	return nil
}

// Init initializes the manager with the shared handler h: it keeps only the
// plugins enabled in the configuration, initializes them, and registers
// their file watchers.
func (m *Manager) Init(h *handler.Handler) error {
	m.lock.Lock()
	defer m.lock.Unlock()

	if m.inited {
		return fmt.Errorf("manager has been initialized")
	}

	if h == nil {
		return fmt.Errorf("handler is nil")
	}

	// Create the Manager-level stopCtx for background goroutines that must
	// survive plugin restarts. It is canceled in stop().
	m.stopCtx, m.stopCancel = context.WithCancel(context.Background())

	m.handler = h

	enabled := map[types.PluginName]Stub{}
	plugins := h.GetConfig().Plugins
	for _, pluginName := range plugins {
		var s Stub
		for name, stub := range m.stubs {
			if name == types.PluginName(pluginName) {
				s = stub
				break
			}
		}
		if s == nil {
			return fmt.Errorf("plugin(%v) not found", pluginName)
		}
		enabled[types.PluginName(pluginName)] = s
	}
	m.stubs = enabled

	for pluginName, stub := range m.stubs {
		if err := stub.Init(h); err != nil {
			return fmt.Errorf("failed to execute Init for plugin(%v): %w", pluginName, err)
		}
	}

	for pluginName, stub := range m.stubs {
		if err := stub.RegisterFileWatchers(m.fileWatcherManager); err != nil {
			m.logger.Error(err, "failed to register file watchers for plugin", "plugin", pluginName)
		}
	}

	if !fileOrDirectoryIsExisted(PluginManagerRootDir) {
		if err := os.Mkdir(PluginManagerRootDir, 0755); err != nil {
			m.logger.Error(err, "failed to create plugin-manager root dir", "rootDir", PluginManagerRootDir)
		} else {
			m.logger.Info("create plugin-manager root dir", "rootDir", PluginManagerRootDir)
		}
	}

	if err := m.fileWatcherManager.Register(&FileWatcherConfig{
		WatchPath:  pluginapi.DevicePluginPath,
		FileNames:  []string{filepath.Base(pluginapi.KubeletSocket)},
		EventTypes: []FileEventType{FileCreated},
		Callback: func(event FileEvent) {
			m.logger.Info("kubelet socket created,restart all plugins", "path", event.Path)
			time.Sleep(3 * time.Second)
			m.restartAllPlugins()
		},
	}); err != nil {
		m.logger.Error(err, "failed to register kubelet socket watcher")
	}

	m.logger.Info("manager initialized successfully")
	// Mark initialized only on success so a failed Init can be retried.
	m.inited = true
	return nil
}

// Start starts all enabled plugins and blocks in the main event loop,
// dispatching plugin signals and OS signals until shutdown.
func (m *Manager) Start() error {
	var ss *types.Signals
	var sigs chan os.Signal
	// Locked setup: start plugins and prepare the event loop. The lock is
	// released before the blocking loop so a concurrent Stop() can acquire it;
	// holding m.lock across the loop would deadlock Stop().
	if err := func() error {
		m.lock.Lock()
		defer m.lock.Unlock()

		for pluginName, stub := range m.stubs {
			if !stub.Enabled() {
				m.logger.V(3).Info("plugin is disabled, skipping", "plugin", pluginName)
				continue
			}
			if err := stub.Start(0); err != nil {
				return fmt.Errorf("failed to start plugin(%v): %w", pluginName, err)
			}
		}

		nodeChs := []chan *v1.Node{}
		for _, stub := range m.stubs {
			if !stub.Enabled() {
				continue
			}
			// cap=1 plus the non-blocking send in distributeNode: a consumer
			// still busy with the previous tick skips this one, breaking the
			// circular wait between a blocked fan-out in the main loop and a
			// plugin blocking on sending a restart signal.
			nodeCh := make(chan *v1.Node, 1)
			nodeChs = append(nodeChs, nodeCh)
			// Drive the health check goroutine with the Manager-level stopCtx:
			// a plugin restart only cancels stub.stopCh, so this goroutine is
			// not killed and the health check keeps working after the first
			// restart.
			go stub.HealthCheckNodeResources(m.stopCtx, nodeCh)
		}

		if err := m.fileWatcherManager.Start(); err != nil {
			return fmt.Errorf("failed to start file watcher manager: %w", err)
		}
		m.logger.Info("file watcher manager started")

		sigs = newOSWatcher(syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT)
		ss = m.handler.GetSignals()

		config := m.handler.GetConfig()
		interval := 180
		nodeResourceHealthCheck := false
		if config != nil {
			if config.NodeResourceHealthCheckInterval != 0 {
				interval = config.NodeResourceHealthCheckInterval
			}
			nodeResourceHealthCheck = config.NodeResourceHealthCheck
		}
		m.logger.Info("node resource health check config loaded",
			"enabled", nodeResourceHealthCheck,
			"intervalSeconds", interval,
			"mockNodeUnhealthy", os.Getenv("MOCK_NODE_UNHEALTHY") == "true")
		// Run the health check GET in a separate goroutine: when the apiserver
		// is unreachable, RetryGetNode can block for tens of seconds and must
		// not occupy the main event loop, which also serves PluginSignal
		// self-healing restarts and OS signals.
		if nodeResourceHealthCheck {
			go m.runNodeResourceHealthCheck(m.stopCtx, nodeChs, interval)
		}
		return nil
	}(); err != nil {
		return err
	}

L:
	for {
		select {
		case <-ss.StopSignal:
			m.stop()
			time.Sleep(2 * time.Second)
			break L
		case signal := <-ss.PluginSignal:
			if m.handlePluginSignal(signal) {
				break L
			}
		case sig := <-sigs:
			switch sig {
			case syscall.SIGHUP:
				m.logger.Info("Received SIGHUP, restarting all plugins.")
				m.restartAllPlugins()
			case syscall.SIGQUIT:
				timestamp := fmt.Sprintf("%v", time.Now().Format("20060102150405"))
				dumpFile := path.Join(PluginManagerRootDir, "coredump_"+timestamp+".txt")
				m.logger.Info("generate core dump file", "dumpfile", dumpFile)
				coredump(dumpFile)
				m.stop()
				time.Sleep(2 * time.Second)
				return fmt.Errorf("Manager is coredumped, exit")
			default:
				m.logger.Info("Received signal, shutting down.", "signal", sig)
				m.stop()
				time.Sleep(2 * time.Second)
				break L
			}
		}
	}
	return nil
}

// handlePluginSignal applies a plugin lifecycle signal. It returns true when the
// manager should exit its event loop (PluginStop), so the caller breaks instead
// of busy-looping on the closed PluginSignal channel.
func (m *Manager) handlePluginSignal(signal types.PluginSignal) bool {
	if plugin, ok := m.stubs[signal.Name]; ok {
		switch signal.Action {
		case types.PluginRestart, types.PluginStart:
			go func() {
				if err := plugin.Start(DefaultDelayStartDuration); err != nil {
					m.logger.Error(err, "failed to restart plugin", "plugin", signal.Name)
				} else {
					m.logger.V(3).Info("plugin restarted", "plugin", signal.Name)
				}
			}()
		case types.PluginStop:
			m.stop()
			return true
		}
	}
	return false
}

// runNodeResourceHealthCheck fetches this node's object every interval
// seconds and distributes it to each plugin's health check consumer, driving
// the self-healing path for resources that dropped to zero.
func (m *Manager) runNodeResourceHealthCheck(ctx context.Context, nodeChs []chan *v1.Node, interval int) {
	ticker := time.NewTicker(time.Duration(interval) * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		m.logger.Info("node resource health check tick triggered",
			"intervalSeconds", interval,
			"mockNodeUnhealthy", os.Getenv("MOCK_NODE_UNHEALTHY") == "true")
		node, err := m.handler.RetryGetNode()
		if err != nil {
			m.logger.Error(err, "failed to get node")
			continue
		}
		if os.Getenv("MOCK_NODE_UNHEALTHY") == "true" {
			for name := range node.Status.Allocatable {
				if name != v1.ResourceCPU && name != v1.ResourceMemory {
					node.Status.Allocatable[name] = resource.MustParse("0")
				}
			}
		}
		distributeNode(nodeChs, node, m.logger)
	}
}

// distributeNode fans out the node snapshot to all health check consumers
// without blocking. A consumer still busy with the previous snapshot skips
// this tick (the next tick delivers again), so no slow consumer can stall
// the manager's main event loop; a stalled loop could not even process
// PluginSignal, SIGHUP, or SIGTERM.
func distributeNode(nodeChs []chan *v1.Node, node *v1.Node, logger logr.Logger) {
	for i, ch := range nodeChs {
		select {
		case ch <- node:
		default:
			logger.Info("node health check consumer busy, skipping this tick", "consumer", i)
		}
	}
}

func (m *Manager) restartAllPlugins() {
	m.logger.Info("restarting all enabled plugins")
	for pluginName, stub := range m.stubs {
		if stub.Enabled() {
			go func(name types.PluginName, s Stub) {
				if err := s.Start(DefaultDelayStartDuration); err != nil {
					m.logger.Error(err, "failed to restart plugin", "plugin", name)
				}
			}(pluginName, stub)
		}
	}
}

// Stop stops the manager and all plugins.
func (m *Manager) Stop() {
	m.stop()
}

func (m *Manager) stop() {
	// stop is idempotent and safe to call concurrently (event loop shutdown and
	// public Stop); the lock serializes the m.stopped check and teardown.
	m.lock.Lock()
	defer m.lock.Unlock()
	if m.stopped {
		return
	}
	if m.stopCancel != nil {
		m.stopCancel()
	}
	if m.fileWatcherManager != nil {
		m.fileWatcherManager.Stop()
	}
	if len(m.stubs) != 0 {
		for _, stub := range m.stubs {
			stub.Stop()
		}
	}
	m.handler.Close()
	m.stopped = true
	m.logger.Info("manager stopped")
}

func newOSWatcher(sigs ...os.Signal) chan os.Signal {
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, sigs...)
	return sigChan
}

func fileOrDirectoryIsExisted(filename string) bool {
	_, err := os.Stat(filename)
	return !os.IsNotExist(err)
}

func coredump(fileName string) {
	stackTrace := stackTrace(true)
	if err := os.WriteFile(fileName, []byte(stackTrace), 0644); err != nil {
		log.GetLogger().Error(err, "failed to write core dump file", "file", fileName)
	}
}

func stackTrace(all bool) string {
	buf := make([]byte, 10240)
	var size int
	for {
		size = runtime.Stack(buf, all)
		if size < len(buf) {
			break
		}
		buf = make([]byte, len(buf)<<1)
	}
	return string(buf[:size])
}
