# device-plugin-for-sail

A Kubernetes device plugin for T-Head SAIL accelerators. It runs as a DaemonSet
on SAIL nodes, discovers devices through the T-Head `libhgml` management library, registers
them with the kubelet, and injects the assigned devices into containers.

## Features

- **Whole-device and MIG registration** — each SAIL, or each MIG instance, is exposed as an
  extended resource (`t-head.cn/ppu` or `t-head.cn/ppu-<spec>`).
- **Scheduler-free topology-aware allocation** — via the kubelet `GetPreferredAllocation`
  API, the plugin prefers topologically aligned device sets (NUMA grouping, optionally
  refined by a per-model partition table). No external scheduler is required.
- **IMEX channel injection** — for SAIL HyperNode cross-node fabric scenarios.
- **CDI support** — device injection through the Container Device Interface as an
  alternative to legacy `DeviceSpec` mounts.
- **Node health self-healing** — re-registers devices if the extended resource drops to zero.

## How it works

The plugin runs as a DaemonSet on SAIL nodes:

1. **Discovery** — the go-hgml `abi` layer loads `libhgml.so` via `dlopen` and enumerates whole devices
   and MIG instances; each is exposed as a kubelet extended resource.
2. **Registration** — the plugin registers its socket with the kubelet and streams device
   health through `ListAndWatch`.
3. **Allocation** — on `Allocate`, the plugin injects the assigned devices either as
   `DeviceSpec` mounts (default) or CDI references (`ENABLE_CDI`). With
   `ENABLE_PREFERRED_TOPOLOGY`, `GetPreferredAllocation` returns a NUMA/partition-aligned set.
4. **Self-healing** — a node health loop re-registers devices if the extended resource drops
   to zero, and a file watcher restarts plugins when the kubelet socket is recreated.

## Requirements

- Kubernetes >= 1.22 (device plugin API `v1beta1`).
- SAIL nodes with the T-Head SAIL driver and SDK installed (the driver provides the
  SAIL device nodes) and the SDK/driver runtime libraries `libhgml.so` / `libuki.so`
  (x86-64; **not bundled** in this repository
  or its container image — see [Runtime libraries](#runtime-libraries)).
- For CDI mode: containerd 1.7+ with CDI enabled (validated with containerd 2.x) and
  Kubernetes v1.31+ (CDI devices are GA in the device plugin API).

## Runtime libraries

The plugin `dlopen`s the T-Head SAIL management library `libhgml.so` at runtime, which in
turn depends on `libuki.so`. Both are proprietary T-Head components shipped with the
T-Head SAIL SDK/driver installed on the node (for example under
`/usr/local/SAIL_SDK/targets/x86_64-linux/lib`). They are **x86-64 only** and are **not
bundled** in this repository or its container image.

The plugin container must be able to load them at runtime. Two options:

1. **Host mount** — mount the node's SDK library directory into the plugin container and
   point `LD_LIBRARY_PATH` at the mount (a commented example is included in
   `install/device-plugin-for-sail-ds.yaml`):

   ```yaml
   env:
     - name: LD_LIBRARY_PATH
       value: /opt/ppu-sdk/lib
   volumeMounts:
     - name: ppu-sdk-lib
       mountPath: /opt/ppu-sdk/lib
       readOnly: true
   volumes:
     - name: ppu-sdk-lib
       hostPath:
         path: /usr/local/SAIL_SDK/targets/x86_64-linux/lib
         type: Directory
   ```

2. **Authorized base image** — build the plugin image from a base image that already
   contains the libraries under a license that permits your distribution.

Building and testing the plugin requires neither these libraries nor SAIL hardware; they
are only needed when the binary runs on a node.

## Quick start

1. Label SAIL nodes: `t-head.cn/ppu.schedule: "true"` (see
   [Naming and label contracts](#naming-and-label-contracts)).
2. Create the service account and least-privilege RBAC: `kubectl apply -f rbac.yaml`.
3. Deploy the plugin: `kubectl apply -f install/device-plugin-for-sail-ds.yaml`.
4. Wait for the DaemonSet pods to become ready.
5. Request SAIL resources in your pod spec, e.g. `t-head.cn/ppu: 1`.

Alternatively, install via Helm (creates the RBAC and an optional partition-table
ConfigMap):

```sh
helm install device-plugin-for-sail install/device-plugin-for-sail -n kube-system \
  --set runtimeLibraries.hostPath=/usr/local/SAIL_SDK/targets/x86_64-linux/lib
```

`runtimeLibraries.hostPath` mounts the node's T-Head SAIL SDK library directory
(`libhgml.so` / `libuki.so`, see [Runtime libraries](#runtime-libraries)) read-only and
sets `LD_LIBRARY_PATH`; leave it empty when using an image that already contains the
libraries. Other useful values:

- `cdi.enabled=true` — CDI injection mode (containerd 1.7+ with CDI, Kubernetes v1.31+).
- `resourceSuffix="-canary"` — advertise `t-head.cn/ppu-canary` and publish
  `t-head.cn-canary_*.json` CDI specs so a canary release coexists with the
  production plugin on the same node.
- `nodeSelector` — extra nodeSelector entries, e.g. to pin a canary to one node.
- `partitionTable.create=false` — skip creating the `ppu-topology-config` ConfigMap
  when another release or the production plugin already owns it in
  `partitionTable.namespace` (the plugin still reads it there).
- `partitionTable.namespace` — namespace of the `ppu-topology-config` ConfigMap;
  empty (default) = the release namespace; set `kube-system` to share a
  production-owned table across namespaces.

**Upgrading from a release whose ConfigMap lived in `kube-system`:** until the
table and all its consumers (standalone manifests, other releases) have
migrated, set `partitionTable.namespace=kube-system` on the upgrade so the
upgraded plugin keeps reading the existing table; with `create=true` in another
namespace Helm would delete its old `kube-system` ConfigMap, and with
`create=false` the plugin would read the release namespace and silently fall
back to NUMA grouping. Also upgrade to an image that contains this change
(the pre-change binary ignores `PARTITION_TABLE_NAMESPACE`): when using
`helm upgrade --reuse-values`, explicitly clear `image.digest` (or set it to the
new image's digest) and set `image.tag` to a release containing this fix,
otherwise the preserved old digest keeps the old binary.

The chart uses fixed resource names (DaemonSet, ServiceAccount, ClusterRole), so
install **one Helm release per cluster**. To run a canary alongside a Helm-managed
production plugin, deploy the standalone DaemonSet manifest with `RESOURCE_SUFFIX`
instead of a second chart release.

> **Preferred allocation**: with `ENABLE_PREFERRED_TOPOLOGY=true`, partition-table
> clique selection reads the `ppu-topology-config` ConfigMap in
> `partitionTable.namespace` (default: the release namespace)
> (`DeviceManagerConf`). The Helm chart can create it; for the standalone DaemonSet,
> provide it yourself. Without it, selection gracefully falls back to NUMA grouping.

## MIG

When MIG instances are present, the plugin reports one extended resource per MIG spec.
For example, given a mix of MIG profiles and whole devices, the node allocatable
becomes:

```yaml
allocatable:
  t-head.cn/ppu: "2"
  t-head.cn/ppu-<profile-a>: "4"
  t-head.cn/ppu-<profile-b>: "4"
```

Request the matching resource in a container:

```yaml
resources:
  limits:
    t-head.cn/ppu-<profile-a>: 1
```

## Topology-aware preferred allocation

Enabled with `ENABLE_PREFERRED_TOPOLOGY=true` (or `--enable-preferred-topology`). The plugin
advertises `GetPreferredAllocationAvailable` and, when the kubelet asks for a preferred
allocation, returns a topologically aligned device set:

- **NUMA grouping** — devices are grouped by NUMA node (collected from
  the driver's per-device procfs information and `/sys/bus/pci/devices/*/numa_node`); the
  plugin prefers a single NUMA group that fits the request, honoring `must_include` devices.
- **Partition-table refinement** — for whole-device resources, if the
  `ppu-topology-config` ConfigMap (in `partitionTable.namespace`, default the
  release namespace; the plugin reads it from `PARTITION_TABLE_NAMESPACE`, which
  the chart sets to the same namespace) provides a `modelsToPartitionTable` for the
  local SAIL model (node label `t-head.cn/ppu_name`), the plugin selects the
  highest-scoring partition (by `allocationScore`, then `ringBusBandwidth`) whose device
  indices are available. MIG resources fall back to NUMA grouping.

If the partition table or model is unavailable, selection degrades gracefully to NUMA
grouping; if NUMA is unknown, it degrades to a deterministic order. This path is independent
of any external scheduler.

## HyperNode (IMEX channels)

For SAIL HyperNode scenarios with a cross-node accelerator fabric (ICN interconnect), the plugin can
inject IMEX channel device nodes into containers. When enabled, every container requesting
`t-head.cn/ppu` automatically receives:

- the IMEX channel-0 capability device node (provided by the driver);

The SAIL communication stack (pccl) auto-detects IMEX channels from these device nodes
(the driver's IMEX capability directory); no environment variable is injected. No pod-spec
changes are needed.

### Configuration

Priority: explicit env/flags > node label > no IMEX.

**Option 1 — explicit configuration:**

```yaml
env:
  - name: IMEX_CHANNEL_IDS
    value: "0"
  - name: IMEX_REQUIRED
    value: "true"
```

**Option 2 — node label (recommended):**

```bash
kubectl label node <node-name> t-head.cn/hypernode-link.deploy_mode=static
```

The plugin reads this label through the Kubernetes API (using the `NODE_NAME` env var) and
auto-enables channel 0 with `required=true`. The label is watched continuously: switching to
`dynamic` disables IMEX injection for subsequent allocations without restarting the plugin,
and switching back to `static` re-enables it. State transitions are recorded as Kubernetes
Events on the node.

At startup, label detection retries within a 60s wall-clock budget (12 attempts, 5s cadence)
so an unreachable API server cannot trip the liveness probe; after the budget it continues
without IMEX and the watch self-heals once reachable. A 10-minute resync covers missed watch
events.

> **Limitation**: containers allocated while IMEX was disabled are not retroactively fixed
> (the device-plugin API cannot amend a completed Allocate); restart them after the label
> state recovers.

For operations, the plugin emits grep-friendly `[IMEX]` log lines: `discovery` (startup
source/enabled/channelCount), `health` (`ok` / `ABNORMAL` / `disabled`, probed at startup and
every 10 minutes), and `mount` (per-Allocate injection result).

## CDI (Container Device Interface)

Enabled with `ENABLE_CDI=true` (or `--enable-cdi`). Instead of `DeviceSpec` mounts, Allocate
returns CDI device references and containerd performs the injection from spec files written
to `/var/run/cdi/`. The in-container result is identical (same device nodes and environment).

Requirements: containerd 1.7+ with CDI enabled (validated with containerd 2.x), and
Kubernetes v1.31+ (the `CdiDevices` field is GA in the device plugin API `v1beta1`).

Specs are written at CDI spec version **0.5.0**: the features used (hostPath device nodes)
require 0.5.0, and containerd 1.7.0-1.7.11 bundles CDI v0.5.4, which rejects newer spec
versions - so 0.5.0 is accepted by every containerd 1.7.x and 2.x. Each spec is validated
and published atomically (unique temp file + rename + fsync); a validation or write
failure before the rename keeps the previous spec on disk.

> The `/var/run/cdi` directory must be mounted from the host (`hostPath`) so containerd can
> read the generated specs. The provided DaemonSet and Helm chart already mount it; if you
> write your own manifest, include this mount or injection will fail.

```yaml
env:
  - name: ENABLE_CDI
    value: "true"
  - name: CDI_VENDOR
    value: "t-head.cn"   # optional default
```

| | DeviceSpec (default) | CDI |
|---|---|---|
| Injection by | kubelet | containerd |
| Allocate returns | `resp.Devices` | `resp.CdiDevices` |
| Spec files | none | `/var/run/cdi/` |
| Requires | nothing extra | containerd 1.7+ with CDI |

### Device inventory lifecycle

SAIL discovery (hgml) runs once at process startup. The device inventory advertised to the
kubelet and the SAIL CDI spec are generated from the same discovery snapshot before
registration, and stay consistent for the process lifetime.

**Runtime SAIL device changes (removal, hot-plug, driver reset that changes UUIDs) require a
plugin process restart** (roll out the DaemonSet or delete the pod): SIGHUP and kubelet
self-healing restarts re-register the existing inventory but do not re-enumerate hardware.
IMEX channels are the exception - the node-label watch adds/removes the IMEX CDI spec
dynamically without a restart.

## Build

```bash
go mod download
CGO_ENABLED=1 go build -o device-plugin-for-sail cmd/main.go
CGO_ENABLED=1 go vet ./...
CGO_ENABLED=1 go test -race -count=1 ./...
```

Dependencies are not vendored in this repository; `go mod download` fetches them
from the module proxy (use `go mod vendor` if you prefer a local vendor tree).

The go-hgml `abi` layer loads `libhgml.so` (which depends on `libuki.so`) via `dlopen` at runtime, so
building and testing do not require the native libraries or SAIL hardware; they are only
needed when the binary runs on a node. The libraries are **not** bundled in this
repository or its container image; see [Runtime libraries](#runtime-libraries) for how
to provide them at deployment time.

## Configuration reference

| Env var | Flag | Default | Purpose |
|---|---|---|---|
| `ENABLE_PREFERRED_TOPOLOGY` | `--enable-preferred-topology` | `false` | Scheduler-free topology-aware preferred allocation |
| `RESOURCE_SUFFIX` | `--resource-suffix` | `""` | Suffix on resource/socket name for canary coexistence |
| `IMEX_CHANNEL_IDS` | `--imex-channel-ids` | `""` | Comma-separated IMEX channel IDs |
| `IMEX_REQUIRED` / `HYPER_LINK_REQUIRED` | `--imex-required` | `false` | Fail startup if required IMEX channels are missing |
| `ENABLE_CDI` | `--enable-cdi` | `false` | Use CDI injection |
| `CDI_VENDOR` | `--cdi-vendor` | `t-head.cn` | CDI vendor name |
| `NODE_NAME` | — | — | Local node name (downward API); for IMEX label/model detection. If unset, node health self-healing is silently disabled |
| `NODE_RESOURCE_HEALTH_CHECK` | — | `true` | Periodic node resource health self-healing |
| `NODE_RESOURCE_CHECK_INTERVAL` | — | `600` | Health check interval in seconds (>= 180) |
| `DEBUG_LOG_FILE` | — | — | Optional file to redirect logs to (replaces stderr output) |
| `DEBUG_LOG_LEVEL` | — | — | Verbosity level for the logger |
| `MOCK_NODE_UNHEALTHY` | — | `false` | Debug only: force non-CPU/memory node resources to read as zero (triggers self-healing restarts) |

## Naming and label contracts

All resource names, the CDI vendor and node labels use the `t-head.cn` brand. The
following names are **stable public contracts**: pod specs, node-labeling tooling and
dashboards reference them, so they should not be renamed casually.

| Name | Value | Role |
|---|---|---|
| Extended-resource prefix | `t-head.cn/ppu` (and `t-head.cn/ppu-<mig-spec>`) | Resource requested in pod specs; fixed |
| CDI vendor | `t-head.cn` | Default CDI vendor (`CDI_VENDOR` / `--cdi-vendor` can override it, but keep the default for compatibility with existing workloads) |
| Node label | `t-head.cn/ppu.schedule` | DaemonSet node selector: `"true"` opts a node into plugin scheduling |
| Node label | `t-head.cn/ppu_name` | SAIL model name, used for partition-table preferred allocation |
| Node label | `t-head.cn/hypernode-link.deploy_mode` | IMEX injection mode: `static` enables channel 0; `dynamic`/absent disables it |

**Cluster labeling**: these are plain Kubernetes node labels; set them yourself:

```bash
# Required: schedule the plugin onto SAIL nodes.
kubectl label node <node-name> t-head.cn/ppu.schedule=true

# Optional: SAIL model, enables partition-table preferred allocation.
kubectl label node <node-name> t-head.cn/ppu_name=<model>

# Optional: only on HyperNode/IMEX fabric nodes.
kubectl label node <node-name> t-head.cn/hypernode-link.deploy_mode=static
```

Without the model label, preferred allocation falls back to NUMA grouping; without the
deploy-mode label, IMEX injection stays off unless `IMEX_CHANNEL_IDS` is set explicitly.

## Development

See [CONTRIBUTING.md](CONTRIBUTING.md) for the development setup, coding conventions, and
pull-request process. In short:

```bash
go mod download
CGO_ENABLED=1 go build ./...
CGO_ENABLED=1 go vet ./...
CGO_ENABLED=1 go test -race -count=1 ./...
golangci-lint run ./...
```

No SAIL hardware or native libraries are needed to build and test — `libhgml.so` is loaded
with `dlopen` at runtime only.

## Community

- [Contributing](CONTRIBUTING.md)
- [Code of Conduct](CODE_OF_CONDUCT.md)
- [Security policy](SECURITY.md)
- [Examples and test manifests](docs/README.md)

## License

Apache License 2.0 — see [LICENSE](LICENSE).

## Chart image pinning

Released charts set `image.digest` to the exact published image digest; a
nonempty `image.digest` overrides `image.tag`. To deploy a different image, clear
`image.digest` (set `""`) and set `image.repository`/`image.tag`, or set
`image.repository` and `image.digest` together.
