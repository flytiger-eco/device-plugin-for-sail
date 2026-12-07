# Examples and test manifests

This directory contains example manifests and scripts for validating SAIL compute and
communication on a cluster running `device-plugin-for-sail`. They are **examples**, not part
of the plugin itself. They reference site-specific images, node labels, and hostnames —
adapt them to your environment before use.

## Prerequisites

- The plugin is deployed and SAIL nodes are labeled (see the root README *Quick start*).
- Some examples are Kubernetes **custom resources** and require the corresponding operator
  to be installed; a vanilla cluster will reject them with `no matches for kind`:
  - `nccl-multi-node-test.yaml` is a Kubeflow **PyTorchJob** (`kubeflow.org/v1`) — requires
    the Kubeflow training-operator.
  - `pccl-cross-node-*.yaml` are Kubeflow **MPIJob** (`kubeflow.org/v1alpha1`, mpi-operator
    v1 schema) — requires mpi-operator. Newer mpi-operator (v2beta1) uses a different schema.
- Cross-node examples also request the `rdma/hca` extended resource and mount host RDMA
  libraries / hugepages; they need nodes with RDMA fabric.

## Layout

| Path | Purpose |
|---|---|
| `yaml/ppu-compute-test.yaml` | Single-node compute test. **Requires** IMEX `channel0`, a full 8-card node, and a CUDA-enabled torch image; it asserts device presence, `torch.cuda` availability, 8 visible devices, and runs an 8-card matmul benchmark. It is not a lightweight smoke test and will fail on non-IMEX nodes. |
| `yaml/nccl-intra-node-test.yaml` | Intra-node NCCL/pccl all-reduce example. |
| `yaml/nccl-multi-node-test.yaml` | Multi-node NCCL/pccl PyTorchJob example. **Known issue**: annotated to run only once the RDMA NIC issue is fixed. |
| `yaml/pccl-cross-node-2node.yaml` | Cross-node pccl MPIJob test (2 nodes). |
| `yaml/pccl-cross-node-8node.yaml` | Cross-node pccl MPIJob test — despite the filename, it runs **7 worker nodes / 56 devices** (`-np 56 -npernode 8`). |
| `scripts/batch-compute-test.sh` | Helper to run a batch of compute test pods. |
| `scripts/nccl_test.py` | Intra-node NCCL/pccl test driver. |
| `scripts/nccl_multinode_test.py` | Multi-node NCCL/pccl test driver. |

## Notes

- Cross-node (HyperNode/IMEX) tests require nodes with the SAIL cross-node fabric and IMEX
  channels enabled (see the root README's *HyperNode* section).
- These examples request `t-head.cn/ppu` resources; ensure the plugin is deployed and
  the nodes are labeled first.
