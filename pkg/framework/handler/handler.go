/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

// Package handler provides the infrastructure handle shared by all device
// plugins: signal channels, logger, configuration, a Kubernetes clientset,
// and node-level helpers such as event emission.
package handler

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/log"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/types"
	"github.com/go-logr/logr"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Option configures a Handler during NewHandler.
type Option func(*Handler) error

// WithConfig sets the configuration used by the Handler.
func WithConfig(config *Config) Option {
	return func(h *Handler) error {
		h.config = config
		return nil
	}
}

// WithClientSet sets the Kubernetes clientset the Handler uses to access the
// API server.
func WithClientSet(clientset *kubernetes.Clientset) Option {
	return func(h *Handler) error {
		h.clientset = clientset
		return nil
	}
}

// Handler is the infrastructure handle shared by all plugins: signal
// channels, logger, config, clientset, and a stopCh used to notify background
// goroutines to exit. It deliberately exposes only the minimal surface the
// runtime actually uses.
type Handler struct {
	signals   *types.Signals
	logger    *logr.Logger
	clientset *kubernetes.Clientset
	lock      *sync.Mutex
	config    *Config
	// stopCh is closed by Close() to notify all background goroutines to exit.
	stopCh chan struct{}
	// closeOnce guards the one-time close of stopCh and PluginSignal so
	// Close is idempotent without nil-ing h.signals (which would race with
	// SendPluginSignal readers).
	closeOnce sync.Once
}

// NewHandler creates a Handler and applies the given options.
func NewHandler(options ...Option) (*Handler, error) {
	l := log.GetLogger().WithValues("module", "handler")
	h := &Handler{
		signals: &types.Signals{
			PluginSignal: make(chan types.PluginSignal),
			StopSignal:   make(chan types.Empty),
		},
		logger: &l,
		lock:   new(sync.Mutex),
		stopCh: make(chan struct{}),
	}
	for _, option := range options {
		if err := option(h); err != nil {
			return nil, fmt.Errorf("failed to apply handler option: %w", err)
		}
	}
	return h, nil
}

// GetSignals returns the shared signal channels. h.signals is immutable
// after NewHandler (Close closes the channels but never replaces the
// struct), so this read needs no lock.
func (h *Handler) GetSignals() *types.Signals {
	return h.signals
}

// SendPluginSignal sends a signal on the plugin signal channel.
//
// This is the only safe entry point for sending on PluginSignal: Close()
// closes the channel, and a direct send would panic with
// send-on-closed-channel. The recover here keeps concurrent sends during
// shutdown from crashing the process. The send is blocking (with recover),
// so signals are never dropped during normal operation; they are silently
// discarded only once the channel is closed.
//
// Note: Close() itself never calls this method.
func (h *Handler) SendPluginSignal(sig types.PluginSignal) {
	defer func() {
		if r := recover(); r != nil {
			// The channel is closed (shutting down); drop the signal.
			return
		}
	}()
	// Capture under the lock: Close() closes the channels but never nils
	// h.signals, so this read cannot race with Close. The recover above
	// still covers a send that lands on the closed channel after Close.
	h.lock.Lock()
	signals := h.signals
	h.lock.Unlock()
	if signals == nil {
		return
	}
	signals.PluginSignal <- sig
}

// GetConfig returns the handler configuration.
func (h *Handler) GetConfig() *Config {
	return h.config
}

// Close stops background tasks and releases the handler's resources.
func (h *Handler) Close() {
	h.lock.Lock()
	defer h.lock.Unlock()

	h.logger.Info("handler closing, stopping background tasks and releasing resources")

	// Close the built-in stop channel (notifying background goroutines to
	// exit) and the plugin signal channel exactly once. h.signals is never
	// nil-ed: SendPluginSignal captures it under h.lock and relies on its
	// recover for sends after close.
	//
	// Note: all stubs are stopped first (by Manager.stop) before
	// close(PluginSignal), and every sender must go through
	// SendPluginSignal (with recover) to avoid send-on-closed panics.
	h.closeOnce.Do(func() {
		close(h.stopCh)
		if h.signals != nil {
			close(h.signals.PluginSignal)
		}
	})
}

// RetryGetNode fetches this node's object, retrying up to three times.
func (h *Handler) RetryGetNode() (*v1.Node, error) {
	if h.config == nil {
		return nil, fmt.Errorf("config is not set")
	}
	nodeName := h.config.NodeName
	if nodeName == "" {
		return nil, fmt.Errorf("node name is empty")
	}

	if h.clientset == nil {
		return nil, fmt.Errorf("clientset is not enabled")
	}

	var getNode = func() (*v1.Node, error) {
		ctx, cancel := context.WithTimeout(context.TODO(), 15*time.Second)
		defer cancel()
		// Health decisions must use a quorum read (default resourceVersion),
		// not an apiserver cache read with RV="0": right after the kubelet
		// recovers or the resource is zeroed, a stale cached object could
		// trigger a false-positive restart.
		return h.clientset.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
	}

	var getErr error
	for i := 0; i < 3; i++ {
		node, err := getNode()
		if err == nil {
			return node, nil
		}
		getErr = err
		h.logger.V(3).Info("retrying get node", "attempt", i+1, "error", err, "nodeName", nodeName)
		time.Sleep(3 * time.Second)
	}

	return nil, getErr
}

// EmitNodeEvent records a Kubernetes Event on this node on a best-effort
// basis, giving operators visibility into key self-healing actions such as
// restarting a plugin after its resource dropped to zero. Failures are only
// logged and never affect the caller's main path; the RBAC rules grant
// create on events.
func (h *Handler) EmitNodeEvent(eventType, reason, message string) {
	if h == nil || h.clientset == nil {
		return
	}
	nodeName := ""
	if h.config != nil {
		nodeName = h.config.NodeName
	}
	if nodeName == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.TODO(), 5*time.Second)
	defer cancel()
	now := metav1.Now()
	_, err := h.clientset.CoreV1().Events("default").Create(ctx, &v1.Event{
		ObjectMeta: metav1.ObjectMeta{
			Name:      fmt.Sprintf("%s.%x", nodeName, now.UnixNano()),
			Namespace: "default",
		},
		InvolvedObject: v1.ObjectReference{
			Kind: "Node",
			Name: nodeName,
		},
		Reason:         reason,
		Message:        message,
		Source:         v1.EventSource{Component: "device-plugin-for-sail"},
		FirstTimestamp: now,
		LastTimestamp:  now,
		Count:          1,
		Type:           eventType,
	}, metav1.CreateOptions{})
	if err != nil {
		h.logger.Error(err, "failed to emit node event", "reason", reason, "node", nodeName)
	}
}
