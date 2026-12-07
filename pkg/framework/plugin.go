/*
 * Copyright 2022-2026 Zhejiang Runhe Cloud Intelligence Technology Co., Ltd.
 * SPDX-License-Identifier: Apache-2.0
 */

package framework

import (
	"context"
	"fmt"
	"net"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/handler"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/log"
	"github.com/flytiger-eco/device-plugin-for-sail/pkg/framework/types"
	"github.com/go-logr/logr"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	v1 "k8s.io/api/core/v1"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

// pluginHandler holds the resolved per-plugin hooks. Each hook is bound to
// the plugin's implementation when the plugin implements the corresponding
// optional interface, and to a default implementation otherwise (see
// setupHandlers).
type pluginHandler struct {
	Enabled func() bool

	Init func(handler *handler.Handler, logger logr.Logger) error

	Start func(ctx context.Context) error

	Close func()

	AddCmdOptions func(*pflag.FlagSet)

	ValidateCmdOptions func() error

	RegisterFileWatchers func(manager *FileWatcherManager) error

	// BuildDevices builds the device list reported to the kubelet.
	BuildDevices func([]types.DeviceID) ([]*pluginapi.Device, error)

	// HealthCheck runs the device health check, reporting unhealthy device IDs on the channel.
	HealthCheck func(ctx context.Context, unhealthyDevice chan types.DeviceID)

	// GetDevicePluginOptions returns the plugin options: whether
	// PreStartContainer is required and whether GetPreferredAllocation is
	// available.
	GetDevicePluginOptions func(context.Context, *pluginapi.Empty) (*pluginapi.DevicePluginOptions, error)

	// ListAndWatch lists devices and streams device changes to the kubelet.
	ListAndWatch func(*pluginapi.Empty, pluginapi.DevicePlugin_ListAndWatchServer) error

	// Allocate handles one container allocation request and populates the response.
	Allocate func(context.Context, *pluginapi.ContainerAllocateRequest, *pluginapi.ContainerAllocateResponse) error

	// PreStartContainer runs the pre-start hook for a container.
	PreStartContainer func(context.Context, *pluginapi.PreStartContainerRequest) (*pluginapi.PreStartContainerResponse, error)

	// GetPreferredAllocation answers the kubelet's preferred-allocation
	// request with a preferred device set.
	GetPreferredAllocation func(ctx context.Context, in *pluginapi.PreferredAllocationRequest, opts ...grpc.CallOption) (*pluginapi.PreferredAllocationResponse, error)

	// HealthCheckNodeResources inspects a node snapshot for plugin-level
	// resource health (e.g. allocatable dropped to zero).
	HealthCheckNodeResources func(ctx context.Context, node *v1.Node)
}

// The DevicePlugin*Interface types below are capability interfaces: a
// plugin implements one to provide the corresponding hook; if absent, the
// stub uses a default implementation (see setupHandlers).

// DevicePluginGetDevicePluginOptionsInterface provides the GetDevicePluginOptions hook.
type DevicePluginGetDevicePluginOptionsInterface interface {
	GetDevicePluginOptions(context.Context, *pluginapi.Empty) (*pluginapi.DevicePluginOptions, error)
}

// DevicePluginAllocateInterface provides the Allocate hook.
type DevicePluginAllocateInterface interface {
	Allocate(context.Context, *pluginapi.ContainerAllocateRequest, *pluginapi.ContainerAllocateResponse) error
}

// DevicePluginPreStartContainerInterface provides the PreStartContainer hook.
type DevicePluginPreStartContainerInterface interface {
	PreStartContainer(context.Context, *pluginapi.PreStartContainerRequest) (*pluginapi.PreStartContainerResponse, error)
}

// DevicePluginListAndWatchInterface provides the ListAndWatch hook.
type DevicePluginListAndWatchInterface interface {
	ListAndWatch(*pluginapi.Empty, pluginapi.DevicePlugin_ListAndWatchServer) error
}

// DevicePluginGetPreferredAllocationInterface provides the GetPreferredAllocation hook.
type DevicePluginGetPreferredAllocationInterface interface {
	GetPreferredAllocation(ctx context.Context, in *pluginapi.PreferredAllocationRequest, opts ...grpc.CallOption) (*pluginapi.PreferredAllocationResponse, error)
}

// DevicePluginHealthCheckInterface provides the HealthCheck hook.
type DevicePluginHealthCheckInterface interface {
	HealthCheck(ctx context.Context, unhealthyDevice chan types.DeviceID)
}

// DevicePluginBuildDevicesInterface provides the BuildDevices hook (required).
type DevicePluginBuildDevicesInterface interface {
	BuildDevices([]types.DeviceID) ([]*pluginapi.Device, error)
}

// DevicePluginEnabledInterface provides the Enabled hook.
type DevicePluginEnabledInterface interface {
	Enabled() bool
}

// DevicePluginInitInterface provides the Init hook.
type DevicePluginInitInterface interface {
	Init(handler *handler.Handler, logger logr.Logger) error
}

// DevicePluginCloseInterface provides the Close hook.
type DevicePluginCloseInterface interface {
	Close()
}

// DevicePluginValidateCmdOptionsInterface provides the ValidateCmdOptions hook.
type DevicePluginValidateCmdOptionsInterface interface {
	ValidateCmdOptions() error
}

// DevicePluginAddCmdOptionsInterface provides the AddCmdOptions hook.
type DevicePluginAddCmdOptionsInterface interface {
	AddCmdOptions(*pflag.FlagSet)
}

// DevicePluginStartInterface provides the Start hook.
type DevicePluginStartInterface interface {
	Start(ctx context.Context) error
}

// DevicePluginRegisterFileWatchersInterface provides the RegisterFileWatchers hook.
type DevicePluginRegisterFileWatchersInterface interface {
	RegisterFileWatchers(manager *FileWatcherManager) error
}

// DevicePluginHealthCheckNodeResourcesInterface provides the HealthCheckNodeResources hook.
type DevicePluginHealthCheckNodeResourcesInterface interface {
	HealthCheckNodeResources(ctx context.Context, node *v1.Node)
}

var _ pluginapi.DevicePluginServer = &devicePluginServer{}

// devicePluginServer adapts the pluginHandler hooks to the kubelet
// DevicePlugin gRPC service.
type devicePluginServer struct {
	logger logr.Logger
	pluginapi.UnimplementedDevicePluginServer
	Signals             *types.Signals
	ignoreAllocateError bool
	dh                  *pluginHandler
}

func (d *devicePluginServer) GetDevicePluginOptions(ctx context.Context, in *pluginapi.Empty) (*pluginapi.DevicePluginOptions, error) {
	return d.dh.GetDevicePluginOptions(ctx, in)
}

func (d *devicePluginServer) ListAndWatch(in *pluginapi.Empty, stream pluginapi.DevicePlugin_ListAndWatchServer) error {
	return d.dh.ListAndWatch(in, stream)
}

func (d *devicePluginServer) Allocate(ctx context.Context, requests *pluginapi.AllocateRequest) (*pluginapi.AllocateResponse, error) {
	resps := &pluginapi.AllocateResponse{
		ContainerResponses: []*pluginapi.ContainerAllocateResponse{},
	}
	for _, req := range requests.ContainerRequests {
		// ContainerResponses are positional: exactly one response per
		// ContainerRequest, in request order. An empty-device request is a
		// protocol violation and is rejected outright; skipping it would
		// shift every later response onto the wrong container.
		if len(req.DevicesIds) == 0 {
			return nil, fmt.Errorf("container allocate request has no device IDs")
		}
		resp := &pluginapi.ContainerAllocateResponse{
			Envs:        map[string]string{},
			Devices:     []*pluginapi.DeviceSpec{},
			Mounts:      []*pluginapi.Mount{},
			Annotations: map[string]string{},
		}

		if err := d.dh.Allocate(ctx, req, resp); err != nil {
			d.logger.Error(err, "failed to allocate device")
			if !d.ignoreAllocateError {
				return nil, err
			}
			// ignore-allocate-error: keep the (possibly partially
			// populated) response at its own position so the 1:1
			// positional contract holds; the kubelet receives a
			// best-effort allocation for this container.
		}
		resps.ContainerResponses = append(resps.ContainerResponses, resp)
	}
	return resps, nil
}

func (d *devicePluginServer) PreStartContainer(ctx context.Context, req *pluginapi.PreStartContainerRequest) (*pluginapi.PreStartContainerResponse, error) {
	resp, err := d.dh.PreStartContainer(ctx, req)
	if err != nil {
		return nil, err
	}

	if resp == nil {
		resp = &pluginapi.PreStartContainerResponse{}
	}

	return resp, nil
}

func (d *devicePluginServer) GetPreferredAllocation(ctx context.Context, in *pluginapi.PreferredAllocationRequest) (*pluginapi.PreferredAllocationResponse, error) {
	return d.dh.GetPreferredAllocation(ctx, in)
}

// Option configures a stub during NewPlugin.
type Option func(*stub) error

// Stub is the manager-facing handle of a registered device plugin; the
// Manager drives the plugin lifecycle through this interface.
type Stub interface {
	Name() types.PluginName
	Enabled() bool
	Init(handler *handler.Handler) error
	AddCmdOptions(c *cobra.Command)
	ValidateCmdOptions() error
	Start(delay time.Duration) error
	Stop()
	RegisterFileWatchers(manager *FileWatcherManager) error
	HealthCheckNodeResources(ctx context.Context, node chan *v1.Node)
}

var _ Stub = &stub{}

// stub is the runtime wrapper around a plugin: it owns the gRPC server, the
// kubelet registration, and the start/restart/stop lifecycle.
type stub struct {
	handler            *handler.Handler
	disabled           bool
	name               types.PluginName
	plugin             interface{}
	dh                 *pluginHandler
	logger             logr.Logger
	unhealthyDevice    chan types.DeviceID
	lock               *sync.Mutex
	socketFile         string
	grpcServer         *grpc.Server
	stopCh             context.Context
	stopCancel         context.CancelFunc
	resourceName       string
	devicePluginServer *devicePluginServer
	msg                []string
}

// WithDevicePluginName sets the plugin name.
func WithDevicePluginName(name types.PluginName) Option {
	return func(s *stub) error {
		s.name = name
		return nil
	}
}

// WithDevicePluginSocketFile sets the Unix socket file name the plugin
// serves on, relative to the kubelet device plugin directory.
func WithDevicePluginSocketFile(socketFile string) Option {
	return func(ds *stub) error {
		ds.socketFile = socketFile
		return nil
	}
}

// WithDevicePluginResourceName sets the extended resource name advertised
// to the kubelet.
func WithDevicePluginResourceName(resourceName string) Option {
	return func(ds *stub) error {
		ds.resourceName = resourceName
		return nil
	}
}

// NewPlugin wraps plugin in a stub, applies the options, resolves the
// capability interfaces the plugin implements, and registers the stub
// with the manager m.
func NewPlugin(plugin interface{}, m *Manager, options ...Option) error {
	dh := &pluginHandler{}
	d := &stub{
		dh:              dh,
		lock:            new(sync.Mutex),
		unhealthyDevice: make(chan types.DeviceID),
		plugin:          plugin,
		devicePluginServer: &devicePluginServer{
			dh:                              dh,
			UnimplementedDevicePluginServer: pluginapi.UnimplementedDevicePluginServer{},
		},
	}

	for _, option := range options {
		if err := option(d); err != nil {
			return fmt.Errorf("failed to init plugin: %w", err)
		}
	}

	d.logger = log.GetLogger().WithValues("plugin", d.name)
	d.devicePluginServer.logger = d.logger
	msg, err := d.setupHandlers()
	if err != nil {
		return fmt.Errorf("failed to setup plugin handlers: %w", err)
	}
	d.msg = msg

	m.register(d)
	return nil
}

// HealthCheckNodeResources keeps receiving node snapshots and running the
// plugin-level health check for as long as the Manager-level ctx is alive.
// It selects on the passed-in ctx (Manager lifecycle), not on d.stopCh
// (stub lifecycle), so a plugin restart does not stop this goroutine.
func (d *stub) HealthCheckNodeResources(ctx context.Context, nodeCh chan *v1.Node) {
	for {
		select {
		case <-ctx.Done():
			return
		case node, ok := <-nodeCh:
			if !ok {
				return
			}
			d.dh.HealthCheckNodeResources(ctx, node)
		}
	}
}

func (d *stub) Name() types.PluginName {
	return d.name
}

func (d *stub) Enabled() bool {
	if d.disabled {
		return false
	}
	return d.dh.Enabled()
}

func (d *stub) Init(h *handler.Handler) error {
	for _, m := range d.msg {
		d.logger.V(3).Info(m)
	}
	d.handler = h
	d.devicePluginServer.Signals = d.handler.GetSignals()
	return d.dh.Init(h, d.logger)
}

func (d *stub) Close() {
	d.dh.Close()
}

func (d *stub) RegisterFileWatchers(manager *FileWatcherManager) error {
	if plugin, ok := d.plugin.(DevicePluginRegisterFileWatchersInterface); ok {
		return plugin.RegisterFileWatchers(manager)
	}
	return nil
}

func (d *stub) AddCmdOptions(c *cobra.Command) {
	f := pflag.NewFlagSet(string(d.name), pflag.ExitOnError)
	d.dh.AddCmdOptions(f)
	f.BoolVar(&d.devicePluginServer.ignoreAllocateError, "ignore-allocate-error", false, "ignore allocate error")

	// Prefix every flag explicitly as <plugin>.CamelCase before merging.
	// AddFlagSet dedups and normalizes using the DESTINATION set's
	// normalizer, so a normalize func on f must not be relied on to rename
	// the merged flags. Names already containing a dot pass through.
	prefixed := pflag.NewFlagSet(string(d.name), pflag.ExitOnError)
	f.VisitAll(func(flag *pflag.Flag) {
		name := flag.Name
		if !strings.Contains(name, ".") {
			name = fmt.Sprintf("%v.%v", d.name, CmdOptionToCamelCase(name))
		}
		renamed := *flag
		renamed.Name = name
		prefixed.AddFlag(&renamed)
	})
	c.Flags().AddFlagSet(prefixed)
}

func (d *stub) ValidateCmdOptions() error {
	return d.dh.ValidateCmdOptions()
}

// setupHandlers binds each pluginHandler hook to the plugin's implementation
// when available, or to a default implementation otherwise.
func (d *stub) setupHandlers() ([]string, error) {
	msg := []string{}
	if plugin, ok := d.plugin.(DevicePluginAddCmdOptionsInterface); ok {
		d.dh.AddCmdOptions = plugin.AddCmdOptions
		msg = append(msg, "plugin implements AddCmdOptions() Function")
	} else {
		d.dh.AddCmdOptions = func(*pflag.FlagSet) {}
	}

	if plugin, ok := d.plugin.(DevicePluginValidateCmdOptionsInterface); ok {
		d.dh.ValidateCmdOptions = plugin.ValidateCmdOptions
		msg = append(msg, "plugin implements ValidateCmdOptions() Function")
	} else {
		d.dh.ValidateCmdOptions = func() error {
			return nil
		}
	}

	if plugin, ok := d.plugin.(DevicePluginInitInterface); ok {
		d.dh.Init = plugin.Init
		msg = append(msg, "plugin implements Init() Function")
	} else {
		d.dh.Init = func(_ *handler.Handler, _ logr.Logger) error {
			return nil
		}
	}

	if plugin, ok := d.plugin.(DevicePluginEnabledInterface); ok {
		d.dh.Enabled = plugin.Enabled
		msg = append(msg, "plugin implements Enabled() Function")
	} else {
		d.dh.Enabled = func() bool {
			return true
		}
	}

	if plugin, ok := d.plugin.(DevicePluginStartInterface); ok {
		d.dh.Start = plugin.Start
		msg = append(msg, "plugin implements Start() Function")
	} else {
		d.dh.Start = func(_ context.Context) error {
			return nil
		}
	}

	d.dh.Close = func() {
		if plugin, ok := d.plugin.(DevicePluginCloseInterface); ok {
			plugin.Close()
		}
	}

	if plugin, ok := d.plugin.(DevicePluginBuildDevicesInterface); ok {
		d.dh.BuildDevices = plugin.BuildDevices
		msg = append(msg, "plugin implements BuildDevices() Function")
	} else {
		d.dh.BuildDevices = func([]types.DeviceID) ([]*pluginapi.Device, error) {
			return nil, fmt.Errorf("BuildDevices function is not implemented, it is required")
		}
	}

	if plugin, ok := d.plugin.(DevicePluginHealthCheckInterface); ok {
		d.dh.HealthCheck = plugin.HealthCheck
		msg = append(msg, "plugin implements HealthCheck() Function")
	} else {
		d.dh.HealthCheck = func(_ context.Context, _ chan types.DeviceID) {}
	}

	if plugin, ok := d.plugin.(DevicePluginGetDevicePluginOptionsInterface); ok {
		d.dh.GetDevicePluginOptions = plugin.GetDevicePluginOptions
		msg = append(msg, "plugin implements GetDevicePluginOptions() Function")
	} else {
		d.dh.GetDevicePluginOptions = func(context.Context, *pluginapi.Empty) (*pluginapi.DevicePluginOptions, error) {
			// Honest advertisement: the default PreStartContainer and
			// GetPreferredAllocation hooks are no-ops, so a plugin that
			// does not implement them must not claim either capability.
			return &pluginapi.DevicePluginOptions{
				PreStartRequired:                false,
				GetPreferredAllocationAvailable: false,
			}, nil
		}
	}

	if plugin, ok := d.plugin.(DevicePluginAllocateInterface); ok {
		d.dh.Allocate = plugin.Allocate
		msg = append(msg, "plugin implements Allocate() Function")
	} else {
		d.dh.Allocate = func(context.Context, *pluginapi.ContainerAllocateRequest, *pluginapi.ContainerAllocateResponse) error {
			return nil
		}
	}

	if plugin, ok := d.plugin.(DevicePluginPreStartContainerInterface); ok {
		d.dh.PreStartContainer = plugin.PreStartContainer
		msg = append(msg, "plugin implements PreStartContainer() Function")
	} else {
		d.dh.PreStartContainer = func(context.Context, *pluginapi.PreStartContainerRequest) (*pluginapi.PreStartContainerResponse, error) {
			return nil, nil
		}
	}

	if plugin, ok := d.plugin.(DevicePluginGetPreferredAllocationInterface); ok {
		d.dh.GetPreferredAllocation = plugin.GetPreferredAllocation
		msg = append(msg, "plugin implements GetPreferredAllocation() Function")
	} else {
		d.dh.GetPreferredAllocation = func(_ context.Context, _ *pluginapi.PreferredAllocationRequest, _ ...grpc.CallOption) (*pluginapi.PreferredAllocationResponse, error) {
			return &pluginapi.PreferredAllocationResponse{}, nil
		}
	}

	if plugin, ok := d.plugin.(DevicePluginRegisterFileWatchersInterface); ok {
		d.dh.RegisterFileWatchers = plugin.RegisterFileWatchers
		msg = append(msg, "plugin implements RegisterFileWatchers() Function")
	} else {
		d.dh.RegisterFileWatchers = func(_ *FileWatcherManager) error {
			return nil
		}
	}

	if plugin, ok := d.plugin.(DevicePluginHealthCheckNodeResourcesInterface); ok {
		d.dh.HealthCheckNodeResources = plugin.HealthCheckNodeResources
		msg = append(msg, "plugin implements HealthCheckNodeResources() Function")
	} else {
		d.dh.HealthCheckNodeResources = func(_ context.Context, _ *v1.Node) {
		}
	}

	if plugin, ok := d.plugin.(DevicePluginListAndWatchInterface); ok {
		d.dh.ListAndWatch = plugin.ListAndWatch
		msg = append(msg, "plugin implements ListAndWatch() Function")
	} else {
		d.dh.ListAndWatch = d.defaultListAndWatch
	}

	return msg, nil
}

// defaultListAndWatch is the fallback used when the plugin does not
// implement ListAndWatch: it sends the full device list once, then re-sends
// on every unhealthy-device signal until stopCh is canceled. Any send
// failure triggers a plugin restart via SendPluginSignal.
//
// Note: the stop context is captured under d.lock at entry and the select
// loop only reads that local value. stop() only cancels the context (it
// never nils d.stopCh) and Start() replaces it under the same lock, so a
// stream goroutine dispatched before Stop() but scheduled after it can
// neither race on the field nor observe a nil context.
func (d *stub) defaultListAndWatch(_ *pluginapi.Empty, stream pluginapi.DevicePlugin_ListAndWatchServer) error {
	d.lock.Lock()
	stopCh := d.stopCh
	d.lock.Unlock()
	if err := d.sendDevices(stream, []types.DeviceID{}); err != nil {
		return err
	}
	for {
		select {
		case <-stopCh.Done():
			d.logger.V(3).Info("got plugin stop signal,stop device plugin function ListAndWatch()")
			return nil
		case devID := <-d.unhealthyDevice:
			d.logger.V(3).Info("got unhealthy device signal,send to new devices to kubelet by ListAndWatch() function again")
			if err := d.sendDevices(stream, []types.DeviceID{devID}); err != nil {
				return err
			}
		}
	}
}

// sendDevices builds the device list and pushes it to the kubelet over the
// stream. On failure it triggers a plugin restart via SendPluginSignal,
// which recovers internally so a channel closed during shutdown cannot
// cause a panic.
func (d *stub) sendDevices(stream pluginapi.DevicePlugin_ListAndWatchServer, unhealthDevices []types.DeviceID) (retErr error) {
	defer func() {
		if retErr != nil {
			d.handler.SendPluginSignal(types.PluginSignal{
				Name:   d.name,
				Action: types.PluginRestart,
			})
			d.logger.Error(retErr, "failed to send devices to kubelet,plugin need to restart")
		}
	}()
	devices, err := d.dh.BuildDevices(unhealthDevices)
	if err != nil {
		return fmt.Errorf("failed to build plugin api devices for kubelet: %w", err)
	}
	d.logger.V(3).Info("send devices to kubelet by ListAndWatch function", "totalDevices", len(devices))
	resp := &pluginapi.ListAndWatchResponse{Devices: devices}
	if err := stream.Send(resp); err != nil {
		return fmt.Errorf("stream send devices failed: %w", err)
	}
	return nil
}

// Start (re)starts the plugin after an optional delay: it stops any previous
// instance, starts the plugin hook and gRPC server, registers with the
// kubelet, and launches the device health check goroutine.
func (d *stub) Start(delay time.Duration) error {
	d.lock.Lock()
	defer d.lock.Unlock()
	if delay > 0 {
		d.logger.V(3).Info("delay start device plugin", "delay", delay)
		time.Sleep(delay)
	}
	// Stop any running server instance.
	d.stop(true)

	// Initialize the stop context and the gRPC server.
	d.stopCh, d.stopCancel = context.WithCancel(context.Background())
	d.grpcServer = grpc.NewServer([]grpc.ServerOption{}...)

	// Start the device plugin.
	if err := d.dh.Start(d.stopCh); err != nil {
		return fmt.Errorf("failed to start device plugin (%v): %w", d.Name(), err)
	}

	// Start serving the device plugin gRPC service.
	if err := d.Serve(); err != nil {
		return fmt.Errorf("failed to serve device plugin(%v): %w", d.Name(), err)
	}

	// Register the device plugin with the kubelet.
	err := d.Register(pluginapi.KubeletSocket, d.socketFile, d.resourceName)
	if err != nil {
		return fmt.Errorf("device plugin(%v): cannot register to kubelet service: %w", d.Name(), err)
	}
	d.logger.Info("device plugin started and registered to kubelet", "plugin", d.name, "socket", d.socketFile)

	// Launch the device health check goroutine.
	go d.dh.HealthCheck(d.stopCh, d.unhealthyDevice)

	return nil
}

// Serve starts the gRPC server listening on the plugin's Unix socket. It
// creates the socket listener, registers the device plugin service, and
// runs the server in a separate goroutine that gives up after repeated
// crashes within a short window. It then dials the socket with a blocking
// connection to wait for the server to come up.
func (d *stub) Serve() error {
	// Create the Unix socket listener.
	sock, err := net.Listen("unix", getFullSocketPath(d.socketFile))
	if err != nil {
		d.logger.Error(err, "failed to create unix socket listener")
		return err
	}
	d.logger.Info("starting to serve on socket file", "file", d.socketFile)

	// Register the device plugin service with the gRPC server.
	pluginapi.RegisterDevicePluginServer(d.grpcServer, d.devicePluginServer)

	// Run the gRPC server in a separate goroutine. Capture local references
	// to srv and stopCh to avoid racing with stop() clearing
	// d.grpcServer/d.stopCh:
	//   - the goroutine only uses the local srv and never touches the
	//     d.grpcServer field;
	//   - stop() cancels stopCh before calling srv.Stop(), so when Serve
	//     returns the goroutine exits instead of retrying in a hot loop.
	srv := d.grpcServer
	stopCh := d.stopCh
	go func() {
		lastCrashTime := time.Now()
		restartCount := 0
		for {
			// Serve function is blocking
			err := srv.Serve(sock)
			if err == nil {
				return
			}

			// If the stub is stopping (stop() has canceled stopCh), exit
			// instead of retrying, so we never spin calling Serve on an
			// already-stopped grpc.Server.
			select {
			case <-stopCh.Done():
				return
			default:
			}

			// Give up if the server crashed too many times within a short window.
			if restartCount > 5 {
				d.logger.Error(err, "device plugin has been restarted more than 5 times within one hour. giving up.")
				// Send through the safe entry point so a channel closed during shutdown cannot panic.
				d.handler.SendPluginSignal(types.PluginSignal{
					Name:   d.name,
					Action: types.PluginStop,
				})
				return
			}

			// Compute the time since the last crash.
			timeSinceLastCrash := time.Since(lastCrashTime).Seconds()
			lastCrashTime = time.Now()

			// Reset the restart counter if more than an hour passed since the last crash.
			if timeSinceLastCrash > 3600 {
				d.logger.V(3).Info("it has been one hour since the last crash, resetting restart count")
				restartCount = 1
			} else {
				d.logger.V(3).Info("server crashed, incrementing restart count")
				restartCount++
			}
		}
	}()

	// Wait for the server to come up by dialing it with a blocking connection.
	conn, err := d.dial(getFullSocketPath(d.socketFile), 5*time.Second)
	if err != nil {
		d.logger.Error(err, "failed to establish connection to gRPC server")
		return err
	}

	// The probe connection has served its purpose; a close error is not actionable.
	_ = conn.Close()
	d.logger.V(3).Info("gRPC server started successfully")

	return nil
}

// Register registers the device plugin with the kubelet at kubeletEndpoint,
// advertising pluginServiceSocketPath as the plugin socket and resourceName
// as the extended resource name.
func (d *stub) Register(kubeletEndpoint, pluginServiceSocketPath, resourceName string) error {
	// Dial the kubelet endpoint with a 5-second timeout.
	conn, err := d.dial(kubeletEndpoint, 5*time.Second)
	if err != nil {
		// Connection failed: the device plugin cannot reach the kubelet service.
		return fmt.Errorf("device plugin (%v) cannot connect to kubelet service: %w", d.Name(), err)
	}
	// Close the connection on return.
	defer func() { _ = conn.Close() }()

	// Create the registration client.
	client := pluginapi.NewRegistrationClient(conn)

	// Fetch the device plugin options.
	option, err := d.dh.GetDevicePluginOptions(context.TODO(), &pluginapi.Empty{})
	if err != nil {
		// Failed to fetch the device plugin options.
		return fmt.Errorf("device plugin (%v) cannot get device plugin options: %w", d.Name(), err)
	}

	// Build the registration request.
	request := &pluginapi.RegisterRequest{
		Version:      pluginapi.Version,
		Endpoint:     pluginServiceSocketPath,
		ResourceName: resourceName,
		Options:      option,
	}

	// Send the registration request.
	if _, err = client.Register(context.Background(), request); err != nil {
		// Registration failed: the device plugin cannot register with the kubelet service.
		return fmt.Errorf("device plugin(%v) cannot register to kubelet service: %w", d.Name(), err)
	}

	// Registration succeeded.
	return nil
}

// Stop stops the device plugin runtime.
func (d *stub) Stop() {
	d.lock.Lock()
	defer d.lock.Unlock()
	d.stop(true)
}

// stop stops the device plugin runtime.
func (d *stub) stop(showLog bool) {

	d.dh.Close()

	// Cancel stopCh before stopping grpcServer: when srv.Serve() returns
	// because of Stop(), the Serve goroutine immediately observes the
	// canceled stopCh and exits instead of retrying on a stopped
	// grpc.Server.
	if d.stopCancel != nil {
		d.stopCancel()
		d.stopCancel = nil
	}
	// d.stopCh deliberately keeps pointing at the canceled context: a
	// late-scheduled ListAndWatch goroutine then observes cancellation
	// instead of racing on a nil-ed field.

	if d.grpcServer != nil {
		d.grpcServer.Stop()
		d.grpcServer = nil
	}

	// cleanup logs its own failures; nothing further can be done here.
	_ = d.cleanup()

	if showLog {
		d.logger.V(3).Info("previous device plugin instance stopped")
	}

}

func (d *stub) cleanup() error {
	socketFile := getFullSocketPath(d.socketFile)
	if _, err := os.Stat(socketFile); err == nil {
		if err := os.Remove(socketFile); err != nil {
			d.logger.Error(err, "failed to remove socket file", "socketFile", socketFile)
			return err
		}
		d.logger.V(3).Info("socket file removed successfully", "file", socketFile)
	}
	return nil
}

func (d *stub) dial(unixSocketPath string, timeout time.Duration) (*grpc.ClientConn, error) {
	// Bound the dial with a timeout context.
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	// Cancel the context on return to avoid leaking resources.
	defer cancel()

	// Establish the client connection with the dial context.
	// TODO: switch to grpc.NewClient once the deprecation transition is complete.
	c, err := grpc.DialContext(ctx, unixSocketPath, //nolint:staticcheck // TODO: migrate to grpc.NewClient
		grpc.WithTransportCredentials(insecure.NewCredentials()), // insecure transport credentials
		// Block until the connection is established.
		// TODO: replace WithBlock, which is deprecated.
		grpc.WithBlock(), //nolint:staticcheck // TODO: migrate to grpc.NewClient
		grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
			// Custom dialer that connects over the Unix socket.
			return (&net.Dialer{}).DialContext(ctx, "unix", addr)
		}),
	)
	if err != nil {
		return nil, err
	}

	return c, nil
}

func getFullSocketPath(socketName string) string {
	return path.Join(pluginapi.DevicePluginPath, socketName)
}

// CmdOptionToCamelCase converts a dashed flag name to CamelCase, e.g.
// "--foo-bar" becomes "FooBar".
func CmdOptionToCamelCase(input string) string {
	// Strip the leading "--".
	input = strings.TrimPrefix(input, "--")

	// Split on "-".
	parts := strings.Split(input, "-")

	if len(parts) == 1 {
		// Uppercase the first character.
		first := parts[0]
		if len(first) > 0 {
			firstRune := []rune(first)[0]
			firstRuneUpper := strings.ToUpper(string(firstRune))
			parts[0] = firstRuneUpper + first[1:]
		}
		return parts[0]
	}

	// Title-case each part.
	titleCase := cases.Title(language.English)
	for i, part := range parts {
		parts[i] = titleCase.String(part)
	}

	// Join all parts into one string.
	return strings.Join(parts, "")
}
