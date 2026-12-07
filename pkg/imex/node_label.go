/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package imex

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	log "k8s.io/klog/v2"
)

const (
	// DeployModeLabelKey controls whether the legacy device plugin injects the
	// shared IMEX channel. Dynamic mode leaves channel allocation to the DRA
	// component instead.
	DeployModeLabelKey = "t-head.cn/hypernode-link.deploy_mode"
	// StaticDeployMode is the deploy-mode label value that enables IMEX channel
	// injection by the device plugin itself.
	StaticDeployMode = "static"
)

const (
	nodeGetTimeout = 15 * time.Second
	minRetryDelay  = time.Second
	maxRetryDelay  = 30 * time.Second

	// defaultResyncInterval is the slow fallback period for the watch: when
	// the connection is alive but events are lost, a fresh GET corrects the
	// state within at most one period.
	defaultResyncInterval = 10 * time.Minute

	eventNamespace = "default"
	eventTimeout   = 5 * time.Second
)

// ChannelProvider returns the channels that the device plugin may inject for
// a new Allocate request.
type ChannelProvider interface {
	Channels() Channels
}

// SyncChannelsFunc synchronizes auxiliary state when the published channels
// change. CDI mode uses it to create or remove the IMEX CDI spec.
type SyncChannelsFunc func(Channels) error

// NodeLabelChannelProvider watches this node's deploy-mode label and exposes
// channel 0 only while the label value is "static". All plugin instances share
// one provider, so a label transition takes effect without restarting them.
type NodeLabelChannelProvider struct {
	client      kubernetes.Interface
	nodeName    string
	sync        SyncChannelsFunc
	discover    func([]int, bool) (Channels, error)
	resyncEvery time.Duration

	applyMu  sync.Mutex
	mu       sync.RWMutex
	channels Channels
}

// NewNodeLabelChannelProvider creates a provider seeded with the channels
// resolved during startup. Run must be started to observe subsequent changes.
func NewNodeLabelChannelProvider(
	client kubernetes.Interface,
	nodeName string,
	initial Channels,
	syncChannels SyncChannelsFunc,
) *NodeLabelChannelProvider {
	return &NodeLabelChannelProvider{
		client:      client,
		nodeName:    nodeName,
		sync:        syncChannels,
		discover:    GetChannels,
		resyncEvery: defaultResyncInterval,
		channels:    cloneChannels(initial),
	}
}

// Channels returns a snapshot safe for concurrent Allocate calls.
func (p *NodeLabelChannelProvider) Channels() Channels {
	if p == nil {
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return cloneChannels(p.channels)
}

// Run watches only the local Node. A fresh GET precedes every watch, so label
// changes that happen while the API server or watch connection is unavailable
// are picked up when connectivity recovers.
func (p *NodeLabelChannelProvider) Run(ctx context.Context) {
	if p == nil || p.client == nil || p.nodeName == "" {
		return
	}

	// The slow resync fallback runs in parallel with the fast watch path and
	// shares the same ctx lifetime.
	go p.resyncLoop(ctx)

	retryDelay := minRetryDelay
	healthLogged := false
	for {
		if ctx.Err() != nil {
			return
		}

		node, err := p.getNode(ctx)
		if err != nil {
			log.Warningf("failed to refresh node %s for IMEX label watch: %v", p.nodeName, err)
			if !waitForRetry(ctx, retryDelay) {
				return
			}
			retryDelay = nextRetryDelay(retryDelay)
			continue
		}
		if err := p.applyNode(node); err != nil {
			log.Warningf("failed to apply IMEX deploy mode for node %s: %v", p.nodeName, err)
			if !waitForRetry(ctx, retryDelay) {
				return
			}
			retryDelay = nextRetryDelay(retryDelay)
			continue
		}
		if !healthLogged {
			// Log health only after the first GET+apply completes, so the
			// line reflects real state rather than a startup transient.
			p.logHealth()
			healthLogged = true
		}

		retryDelay = minRetryDelay
		w, err := p.client.CoreV1().Nodes().Watch(ctx, metav1.ListOptions{
			FieldSelector:       fields.OneTermEqualSelector("metadata.name", p.nodeName).String(),
			ResourceVersion:     node.ResourceVersion,
			AllowWatchBookmarks: true,
		})
		if err != nil {
			log.Warningf("failed to watch node %s for IMEX label changes: %v", p.nodeName, err)
			if !waitForRetry(ctx, retryDelay) {
				return
			}
			retryDelay = nextRetryDelay(retryDelay)
			continue
		}

		err = p.consumeWatch(ctx, w)
		w.Stop()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Warningf("node %s IMEX label watch ended: %v", p.nodeName, err)
		}
		if !waitForRetry(ctx, retryDelay) {
			return
		}
		retryDelay = nextRetryDelay(retryDelay)
	}
}

func (p *NodeLabelChannelProvider) getNode(ctx context.Context) (*v1.Node, error) {
	getCtx, cancel := context.WithTimeout(ctx, nodeGetTimeout)
	defer cancel()
	return p.client.CoreV1().Nodes().Get(getCtx, p.nodeName, metav1.GetOptions{})
}

func (p *NodeLabelChannelProvider) consumeWatch(ctx context.Context, w watch.Interface) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case event, ok := <-w.ResultChan():
			if !ok {
				return fmt.Errorf("watch result channel closed")
			}
			switch event.Type {
			case watch.Added, watch.Modified:
				node, ok := event.Object.(*v1.Node)
				if !ok {
					return fmt.Errorf("unexpected watch object %T", event.Object)
				}
				if node.Name == p.nodeName {
					if err := p.applyNode(node); err != nil {
						return err
					}
				}
			case watch.Deleted:
				p.disable("node deleted")
				return fmt.Errorf("node deleted")
			case watch.Error:
				return fmt.Errorf("API server returned a watch error")
			case watch.Bookmark:
				// A bookmark advances the watch resource version but carries no
				// label state to apply.
			}
		}
	}
}

func (p *NodeLabelChannelProvider) applyNode(node *v1.Node) error {
	if node == nil {
		return fmt.Errorf("node is nil")
	}
	if node.Labels[DeployModeLabelKey] != StaticDeployMode {
		if p.disable(fmt.Sprintf("%s=%q", DeployModeLabelKey, node.Labels[DeployModeLabelKey])) {
			p.emitNodeEvent(node, "IMEXChannelsDisabled",
				fmt.Sprintf("node label %s is %q; IMEX channel injection disabled for new allocations",
					DeployModeLabelKey, node.Labels[DeployModeLabelKey]))
		}
		return nil
	}

	p.applyMu.Lock()
	defer p.applyMu.Unlock()
	if p.enabled() {
		return nil
	}

	channels, err := p.discover([]int{0}, true)
	if err != nil {
		return err
	}
	if p.sync != nil {
		if err := p.sync(channels); err != nil {
			return fmt.Errorf("synchronize IMEX channels: %w", err)
		}
	}
	p.setChannels(channels)
	log.Infof("node label %s=static detected, enabled IMEX channel 0 for new allocations", DeployModeLabelKey)
	p.emitNodeEvent(node, "IMEXChannelsEnabled",
		fmt.Sprintf("node label %s=static; IMEX channel 0 enabled for new allocations", DeployModeLabelKey))
	return nil
}

// disable clears the published channels. It reports whether a state transition
// actually happened, so the caller can decide whether to emit an Event.
func (p *NodeLabelChannelProvider) disable(reason string) bool {
	p.applyMu.Lock()
	defer p.applyMu.Unlock()
	if !p.enabled() {
		return false
	}
	p.setChannels(nil)
	if p.sync != nil {
		if err := p.sync(nil); err != nil {
			log.Warningf("failed to remove disabled IMEX channel state: %v", err)
		}
	}
	log.Infof("disabled IMEX channel injection for new allocations: %s", reason)
	return true
}

func (p *NodeLabelChannelProvider) enabled() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return len(p.channels) > 0
}

func (p *NodeLabelChannelProvider) setChannels(channels Channels) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.channels = cloneChannels(channels)
}

// resyncLoop is the slow fallback for the watch: every resyncEvery it re-GETs
// the local node and applies its label state, covering the case where the
// watch connection is alive but events were lost. Errors are logged instead
// of returning, so the watch loop's own reconnect/backoff semantics are not
// disturbed. Concurrency with the watch path is safe because applyMu
// serializes applyNode/disable, both of which are idempotent.
func (p *NodeLabelChannelProvider) resyncLoop(ctx context.Context) {
	if p == nil || p.client == nil || p.nodeName == "" {
		return
	}
	every := p.resyncEvery
	if every <= 0 {
		every = defaultResyncInterval
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		node, err := p.getNode(ctx)
		if err != nil {
			log.Warningf("IMEX label resync failed to get node %s: %v", p.nodeName, err)
			continue
		}
		if err := p.applyNode(node); err != nil {
			log.Warningf("IMEX label resync failed to apply node %s: %v", p.nodeName, err)
		}
		p.logHealth()
	}
}

// logHealth logs the IMEX health status: when enabled it probes whether the
// channel devices still exist, and when disabled it logs the disabled state.
// It runs once at startup and on every resync period, providing a continuously
// greppable health signal. The probe is read-only and never changes the
// published state.
func (p *NodeLabelChannelProvider) logHealth() {
	if p == nil {
		return
	}
	channels := p.Channels()
	if len(channels) == 0 {
		log.Infof("[IMEX] health: disabled, channel injection not active")
		return
	}
	ids := make([]int, 0, len(channels))
	for _, ch := range channels {
		id, err := strconv.Atoi(ch.ID)
		if err != nil {
			log.Warningf("[IMEX] health: ABNORMAL, unparsable channel ID %q", ch.ID)
			return
		}
		ids = append(ids, id)
	}
	if _, err := p.discover(ids, true); err != nil {
		log.Warningf("[IMEX] health: ABNORMAL, enabled but channel device missing: %v", err)
		return
	}
	log.Infof("[IMEX] health: ok, %d channel device(s) present", len(ids))
}

// emitNodeEvent records a Normal Event on the local node on a best-effort
// basis so operators can observe IMEX state transitions. Failures are only
// logged and never affect the main path.
func (p *NodeLabelChannelProvider) emitNodeEvent(node *v1.Node, reason, message string) {
	if p == nil || p.client == nil || node == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), eventTimeout)
	defer cancel()
	now := metav1.Now()
	_, err := p.client.CoreV1().Events(eventNamespace).Create(ctx, &v1.Event{
		ObjectMeta: metav1.ObjectMeta{
			Name:      fmt.Sprintf("%s.%x", node.Name, now.UnixNano()),
			Namespace: eventNamespace,
		},
		InvolvedObject: v1.ObjectReference{
			Kind: "Node",
			Name: node.Name,
			UID:  node.UID,
		},
		Reason:         reason,
		Message:        message,
		Source:         v1.EventSource{Component: "device-plugin-for-sail"},
		FirstTimestamp: now,
		LastTimestamp:  now,
		Count:          1,
		Type:           v1.EventTypeNormal,
	}, metav1.CreateOptions{})
	if err != nil {
		log.Warningf("failed to emit node event %s for node %s: %v", reason, node.Name, err)
	}
}

func cloneChannels(channels Channels) Channels {
	if len(channels) == 0 {
		return nil
	}
	cloned := make(Channels, len(channels))
	for i, channel := range channels {
		if channel == nil {
			continue
		}
		channelCopy := *channel
		cloned[i] = &channelCopy
	}
	return cloned
}

func waitForRetry(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func nextRetryDelay(current time.Duration) time.Duration {
	next := current * 2
	if next > maxRetryDelay {
		return maxRetryDelay
	}
	return next
}
