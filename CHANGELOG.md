# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

Open-source redesign of the device plugin: release-tree cleanup, reproducible
builds, and documented public contracts.

### Added

- This changelog.
- Helm chart values: `resourceSuffix` (canary coexistence with the production
  plugin), `runtimeLibraries.hostPath`/`mountPath` (read-only mount of the
  node's T-Head SAIL SDK libraries + `LD_LIBRARY_PATH`), `nodeSelector` (pin a
  release to specific nodes), `partitionTable.create` (skip creating the
  `ppu-topology-config` ConfigMap when another release or the production plugin
  already owns it in that namespace) and `partitionTable.namespace` (namespace
  of the ConfigMap, default the release namespace; `kube-system` shares a
  production-owned table). Upgrades from releases whose ConfigMap lived in
  `kube-system` should set `partitionTable.namespace=kube-system` until the
  table and all consumers migrate, and must select an image containing this
  change (clear/replace `image.digest` and set a new `image.tag` when using
  `--reuse-values`), since pre-change binaries ignore
  `PARTITION_TABLE_NAMESPACE`.
- Startup validation of `RESOURCE_SUFFIX` and the (suffix-scoped) CDI vendor
  against a safe charset; the SAIL and IMEX spec generators reject unsafe
  vendors before any file is written or removed, so a misconfigured suffix can
  never escape the CDI directory.
- README "Runtime libraries" section: `libhgml.so` / `libuki.so` are proprietary
  T-Head SAIL SDK/driver components (x86-64), loaded via `dlopen` at runtime and
  provided by a host mount or an authorized base image — not bundled in the repo
  or its image. A commented host-mount example ships in the standalone DaemonSet.
- README "Naming and label contracts" section: the `t-head.cn/ppu` resource
  prefix, the `t-head.cn` CDI vendor, and the `t-head.cn/ppu.schedule`,
  `t-head.cn/ppu_name` and `t-head.cn/hypernode-link.deploy_mode` node labels
  are documented as stable public contracts under the t-head.cn brand, with
  cluster labeling instructions.
- DaemonSet manifests (standalone and Helm): tolerate-all-taints tolerations so
  the plugin schedules on tainted/dedicated SAIL nodes.

### Changed

- Device enumeration now depends on the public `github.com/flytiger-eco/go-hgml`
  module (raw `abi` layer) instead of an in-tree binding; `GetPPUDeviceCount`
  takes an `abi.Interface` and the MIG walker uses `abi.Device`/`abi.Status`.

- Allocate now rejects unknown device IDs in both CDI and DeviceSpec modes
  (a stale kubelet checkpoint after device replacement fails admission loudly
  instead of starting a container without its device), and the framework
  rejects zero-device container requests outright to preserve the positional
  1:1 request/response contract.
- MIG enumeration: a failed MIG probe or instance walk skips the device
  instead of misadvertising a MIG card as a whole SAIL or committing partial
  instances; `NotSupported`/zero max count and capable-but-unconfigured cards
  are correctly reported as whole SAILs.
- An unparseable explicit IMEX configuration (`IMEX_CHANNEL_IDS` /
  `--imex-channel-ids`) now fails startup instead of warning and continuing
  without IMEX.
- CDI canary isolation: the CDI vendor is scoped by `RESOURCE_SUFFIX` before
  spec generation, the IMEX label watch and plugin registration, so a canary
  publishes `t-head.cn-<suffix>_*.json` and never writes or
  empty-set-removes the production spec files in a shared `/var/run/cdi`.
- Framework lifecycle hardening: ListAndWatch/file-watcher/signal-handler
  goroutines capture their stop channels under lock and fields are never
  nil-ed on stop (data-race and nil-dereference fixes); the file watcher
  supports direct file watches, registration after Start and Stop→Start→Stop
  restarts; `manager.Init` marks itself initialized only on success so a
  failed Init is retryable; per-plugin CLI flags are prefixed explicitly
  before merging; the default `GetDevicePluginOptions` honestly reports
  `false/false` for the no-op default hooks.
- CDI injection hardening: specs are pinned to CDI spec version 0.5.0 (accepted
  by every containerd 1.7.x/2.x), validated and published atomically (temp file
  + rename + fsync); the kubelet device inventory and the SAIL CDI spec are
  generated from the same startup discovery snapshot, while IMEX specs follow
  the node-label watch dynamically.
- Dockerfile: reproducible build — dependencies resolved from the committed
  `go.mod`/`go.sum` via `go mod vendor` and compiled with `-mod=vendor` (no
  `go mod tidy`), neutral `GOPROXY` default (overridable build arg), legacy
  `GO111MODULE` dropped; compatible with both BuildKit and the legacy builder.
- RBAC (standalone and Helm): cluster-wide `configmaps get` narrowed to a
  `kube-system` Role scoped to the `ppu-topology-config` ConfigMap.
- DaemonSets (standalone and Helm): dropped `hostNetwork`/`hostPID`/`hostIPC`
  (kubelet via unix socket, API server via pod network + ServiceAccount) and
  the host `/proc` mount: the driver entries the plugin reads
  (`/proc/driver/alixpu`, `/sys/bus/pci`) are kernel-global and visible through
  the container's own procfs/sysfs; runc's proc-safety check also rejects
  hostPath subdirectories mounted inside `/proc`.
- Helm chart: `kubeVersion` constraint accepts distribution prerelease builds
  (e.g. `v1.37.2-dist.1`); `imex.channelIDs=0` set via `--set` is no
  longer coerced to a falsy int and silently dropped.
- CI: golangci-lint pinned to v2.15.0 (installed with the job's Go toolchain)
  and lint failures now block merges (`continue-on-error` removed).

### Removed

- In-tree `pkg/hgml` cgo binding; its role is now filled by `go-hgml/abi`.

- Vendored Go dependencies (`vendor/`); dependencies are declared in `go.mod`
  and fetched at build time. NOTICE updated accordingly.
- Proprietary runtime binaries `dep/libhgml.so` and `dep/libuki.so` from the
  repository and the container image; they are provided separately at runtime
  by the T-Head SAIL SDK/driver and are not redistributed here.
- Internal CI configuration removed from the public tree.
- `base/Dockerfile`: an undocumented training-style base image unrelated to the
  plugin.
- `docs/cdi-refresh-design.md` internal design note (and references to it).
- Dead flag surface `handler.Config.AddCmdOptions` / `Config.EnableCDI`: never
  wired into the root command (production flags live in `cmd/command`); calling
  it would have panicked on flag redefinition.
- Dead Helm `serviceAccountName` helper referencing a nonexistent
  `.Values.serviceAccount`.
