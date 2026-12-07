/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package framework

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/handler"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/types"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"google.golang.org/grpc"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

// testDevicePlugin is a minimal plugin: it only implements BuildDevices, so
// every other hook (including ListAndWatch and GetDevicePluginOptions) falls
// back to the framework default under test.
type testDevicePlugin struct{}

func (p *testDevicePlugin) BuildDevices(_ []types.DeviceID) ([]*pluginapi.Device, error) {
	return []*pluginapi.Device{{ID: "dev-0", Health: pluginapi.Healthy}}, nil
}

// fakeListAndWatchServer implements pluginapi.DevicePlugin_ListAndWatchServer
// by embedding grpc.ServerStream; only Send is ever called by the code under
// test.
type fakeListAndWatchServer struct {
	grpc.ServerStream
	send func(*pluginapi.ListAndWatchResponse) error
}

func (f *fakeListAndWatchServer) Send(resp *pluginapi.ListAndWatchResponse) error {
	return f.send(resp)
}

// newTestStub builds a registered stub with a handler attached, mirroring the
// production NewPlugin -> Manager.Init wiring without starting a gRPC server.
func newTestStub(t *testing.T, name types.PluginName, plugin interface{}) *stub {
	t.Helper()
	m := NewManager()
	if err := NewPlugin(plugin, m,
		WithDevicePluginName(name),
		WithDevicePluginSocketFile(string(name)+".sock"),
	); err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}
	d, ok := m.stubs[name].(*stub)
	if !ok {
		t.Fatalf("plugin %q not registered as *stub", name)
	}
	h, err := handler.NewHandler()
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	t.Cleanup(h.Close)
	if err := d.Init(h); err != nil {
		t.Fatalf("stub.Init: %v", err)
	}
	return d
}

// startStubContext initializes the stub stop context exactly like Start does,
// without the socket/kubelet side effects.
func startStubContext(d *stub) {
	d.lock.Lock()
	d.stopCh, d.stopCancel = context.WithCancel(context.Background())
	d.lock.Unlock()
}

// TestStubListAndWatchStopStartRace is a CR-4 regression test: a ListAndWatch
// stream goroutine dispatched before Stop() but scheduled after stop() cleared
// d.stopCh used to read the field without synchronization, racing with the
// locked writes in Start/stop and panicking on a nil context. Run under -race.
func TestStubListAndWatchStopStartRace(t *testing.T) {
	d := newTestStub(t, "race-plugin", &testDevicePlugin{})
	startStubContext(d)
	stream := &fakeListAndWatchServer{send: func(*pluginapi.ListAndWatchResponse) error { return nil }}

	var wg sync.WaitGroup
	done := make(chan struct{})
	// Stream goroutines: each call re-reads the stop context at entry, so the
	// entry read overlaps Stop()/Start() field writes.
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				if err := d.defaultListAndWatch(&pluginapi.Empty{}, stream); err != nil {
					t.Errorf("defaultListAndWatch: %v", err)
					return
				}
			}
		}()
	}
	// Lifecycle goroutine: Stop() followed by the same stop-context
	// re-initialization Start() performs under d.lock.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			d.Stop()
			startStubContext(d)
		}
		d.Stop()
		close(done)
	}()
	wg.Wait()
}

// TestStubListAndWatchExitsOnStop verifies the lifecycle contract around the
// CR-4 fix: a running default ListAndWatch exits cleanly when Stop() cancels
// the stop context, and a fresh stream works again after a restart.
func TestStubListAndWatchExitsOnStop(t *testing.T) {
	d := newTestStub(t, "lifecycle-plugin", &testDevicePlugin{})
	startStubContext(d)

	sent := make(chan struct{}, 1)
	stream := &fakeListAndWatchServer{send: func(*pluginapi.ListAndWatchResponse) error {
		select {
		case sent <- struct{}{}:
		default:
		}
		return nil
	}}

	runStream := func() <-chan error {
		errCh := make(chan error, 1)
		go func() { errCh <- d.defaultListAndWatch(&pluginapi.Empty{}, stream) }()
		select {
		case <-sent:
		case <-time.After(2 * time.Second):
			t.Fatal("initial device list was not sent")
		}
		return errCh
	}

	// First run: Stop() must terminate the stream goroutine.
	errCh := runStream()
	d.Stop()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("ListAndWatch returned error on stop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ListAndWatch did not exit after Stop()")
	}

	// Restart: a new stream must work and exit on the next Stop().
	startStubContext(d)
	errCh = runStream()
	d.Stop()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("ListAndWatch returned error on second stop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ListAndWatch did not exit after restart + Stop()")
	}
}

// flagTestPlugin exercises per-plugin flag registration and binding.
type flagTestPlugin struct {
	workerCount int
	custom      string
}

func (p *flagTestPlugin) AddCmdOptions(f *pflag.FlagSet) {
	f.IntVar(&p.workerCount, "worker-count", 1, "worker count")
	f.StringVar(&p.custom, "custom.Name", "", "already-dotted name passes through")
}

// TestAddCmdOptionsMultiPluginFlags is a CR-5 regression test: flag
// normalization set on the temporary FlagSet is ignored by AddFlagSet (which
// normalizes with the destination set), so the intended <plugin>.CamelCase
// flags never existed and the first plugin's ignore-allocate-error silently
// won for every plugin.
func TestAddCmdOptionsMultiPluginFlags(t *testing.T) {
	m := NewManager()
	pa := &flagTestPlugin{}
	pb := &flagTestPlugin{}
	if err := NewPlugin(pa, m, WithDevicePluginName("alpha-plugin")); err != nil {
		t.Fatalf("NewPlugin alpha: %v", err)
	}
	if err := NewPlugin(pb, m, WithDevicePluginName("beta-plugin")); err != nil {
		t.Fatalf("NewPlugin beta: %v", err)
	}
	c := &cobra.Command{Use: "test"}
	m.AddCmdOptions(c)

	for _, name := range []string{
		"alpha-plugin.IgnoreAllocateError",
		"beta-plugin.IgnoreAllocateError",
		"alpha-plugin.WorkerCount",
		"beta-plugin.WorkerCount",
		"custom.Name",
	} {
		if c.Flags().Lookup(name) == nil {
			t.Errorf("expected flag %q to exist", name)
		}
	}
	for _, name := range []string{"ignore-allocate-error", "worker-count"} {
		if c.Flags().Lookup(name) != nil {
			t.Errorf("unprefixed flag %q must not exist", name)
		}
	}

	if err := c.Flags().Parse([]string{
		"--alpha-plugin.IgnoreAllocateError=true",
		"--beta-plugin.WorkerCount=7",
	}); err != nil {
		t.Fatalf("parse prefixed flags: %v", err)
	}
	da := m.stubs["alpha-plugin"].(*stub)
	db := m.stubs["beta-plugin"].(*stub)
	if !da.devicePluginServer.ignoreAllocateError {
		t.Error("alpha-plugin.IgnoreAllocateError did not bind to the alpha stub")
	}
	if db.devicePluginServer.ignoreAllocateError {
		t.Error("beta stub must keep ignoreAllocateError=false")
	}
	if pa.workerCount != 1 {
		t.Errorf("alpha workerCount = %d, want 1", pa.workerCount)
	}
	if pb.workerCount != 7 {
		t.Errorf("beta workerCount = %d, want 7", pb.workerCount)
	}
}

// optionsTestPlugin implements GetDevicePluginOptions to verify the framework
// passes an explicit implementation through unchanged.
type optionsTestPlugin struct {
	testDevicePlugin
}

func (p *optionsTestPlugin) GetDevicePluginOptions(context.Context, *pluginapi.Empty) (*pluginapi.DevicePluginOptions, error) {
	return &pluginapi.DevicePluginOptions{
		PreStartRequired:                true,
		GetPreferredAllocationAvailable: true,
	}, nil
}

// TestDefaultDevicePluginOptions is a CR-7 regression test: a plugin that
// implements neither PreStartContainer nor GetPreferredAllocation must not
// advertise them as available.
func TestDefaultDevicePluginOptions(t *testing.T) {
	d := newTestStub(t, "opts-plugin", &testDevicePlugin{})
	opts, err := d.dh.GetDevicePluginOptions(context.Background(), &pluginapi.Empty{})
	if err != nil {
		t.Fatalf("GetDevicePluginOptions: %v", err)
	}
	if opts.PreStartRequired || opts.GetPreferredAllocationAvailable {
		t.Errorf("default options must advertise false/false, got %+v", opts)
	}

	explicit := newTestStub(t, "opts-explicit-plugin", &optionsTestPlugin{})
	opts, err = explicit.dh.GetDevicePluginOptions(context.Background(), &pluginapi.Empty{})
	if err != nil {
		t.Fatalf("explicit GetDevicePluginOptions: %v", err)
	}
	if !opts.PreStartRequired || !opts.GetPreferredAllocationAvailable {
		t.Errorf("explicit options must pass through unchanged, got %+v", opts)
	}
}

// allocateTestPlugin fails allocation for a chosen device ID and otherwise
// records the allocated ID in the response env.
type allocateTestPlugin struct {
	testDevicePlugin
	failOn string
}

func (p *allocateTestPlugin) Allocate(_ context.Context, req *pluginapi.ContainerAllocateRequest, resp *pluginapi.ContainerAllocateResponse) error {
	if len(req.DevicesIds) > 0 && req.DevicesIds[0] == p.failOn {
		return fmt.Errorf("allocation failed for %s", req.DevicesIds[0])
	}
	if len(req.DevicesIds) > 0 {
		resp.Envs["ALLOCATED"] = req.DevicesIds[0]
	}
	return nil
}

// TestAllocateRejectsEmptyDeviceRequest is a CR-8 regression test: skipping
// empty-device requests shifts every later response onto the wrong container,
// so they must be rejected instead.
func TestAllocateRejectsEmptyDeviceRequest(t *testing.T) {
	d := newTestStub(t, "alloc-plugin", &allocateTestPlugin{})
	_, err := d.devicePluginServer.Allocate(context.Background(), &pluginapi.AllocateRequest{
		ContainerRequests: []*pluginapi.ContainerAllocateRequest{
			{DevicesIds: []string{"dev-0"}},
			{DevicesIds: nil},
			{DevicesIds: []string{"dev-1"}},
		},
	})
	if err == nil {
		t.Fatal("an empty-device container request must be rejected, not skipped")
	}
}

// TestAllocatePositionalResponses locks the 1:1 positional contract and the
// documented ignore-allocate-error partial-response semantics.
func TestAllocatePositionalResponses(t *testing.T) {
	requests := &pluginapi.AllocateRequest{
		ContainerRequests: []*pluginapi.ContainerAllocateRequest{
			{DevicesIds: []string{"dev-a"}},
			{DevicesIds: []string{"dev-b"}},
		},
	}

	d := newTestStub(t, "alloc-ok-plugin", &allocateTestPlugin{})
	resp, err := d.devicePluginServer.Allocate(context.Background(), requests)
	if err != nil {
		t.Fatalf("Allocate: %v", err)
	}
	if len(resp.ContainerResponses) != 2 {
		t.Fatalf("got %d responses, want 2 (1:1 with requests)", len(resp.ContainerResponses))
	}
	if resp.ContainerResponses[0].Envs["ALLOCATED"] != "dev-a" ||
		resp.ContainerResponses[1].Envs["ALLOCATED"] != "dev-b" {
		t.Errorf("responses out of order: %+v", resp.ContainerResponses)
	}

	// Without ignore-allocate-error a hook failure aborts the whole call.
	strict := newTestStub(t, "alloc-strict-plugin", &allocateTestPlugin{failOn: "dev-a"})
	if _, err := strict.devicePluginServer.Allocate(context.Background(), requests); err == nil {
		t.Fatal("hook failure must abort Allocate when ignoreAllocateError=false")
	}

	// With ignore-allocate-error the failed container still gets a response
	// at its own position; later containers are unaffected.
	lenient := newTestStub(t, "alloc-lenient-plugin", &allocateTestPlugin{failOn: "dev-a"})
	lenient.devicePluginServer.ignoreAllocateError = true
	resp, err = lenient.devicePluginServer.Allocate(context.Background(), requests)
	if err != nil {
		t.Fatalf("Allocate with ignoreAllocateError: %v", err)
	}
	if len(resp.ContainerResponses) != 2 {
		t.Fatalf("got %d responses, want 2 (partial responses keep 1:1)", len(resp.ContainerResponses))
	}
	if resp.ContainerResponses[0].Envs["ALLOCATED"] != "" {
		t.Errorf("failed container response must stay at position 0, got %+v", resp.ContainerResponses[0])
	}
	if resp.ContainerResponses[1].Envs["ALLOCATED"] != "dev-b" {
		t.Errorf("second container response shifted: %+v", resp.ContainerResponses[1])
	}
}
