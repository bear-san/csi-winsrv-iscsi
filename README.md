# csi-winsrv-iscsi

English | [日本語](README_ja.md)

A CSI driver that uses the **iSCSI Target Server of Windows Server** as storage for Kubernetes. When a PersistentVolume is provisioned, the driver creates a VHDX and a dedicated iSCSI target on Windows Server, and the node running the Pod logs in to the target and mounts the volume.

> **Status: under development, not released yet.** The agent (milestone M1) has passed its integration test on a real Windows Server. The controller and the node plugin (M2) pass [csi-sanity](https://github.com/kubernetes-csi/csi-test) and have been verified on a real cluster (create a PVC, mount it in a Pod, delete it). M3 (expansion, raw block volumes, capacity, metrics, orphan detection) is implemented and passes csi-sanity; the external storage E2E suite has yet to be run on a real cluster.

## Architecture

```mermaid
flowchart LR
  subgraph k8s["Kubernetes cluster"]
    controller["Controller<br/>(Deployment)"]
    node["Node plugin<br/>(DaemonSet)"]
  end
  subgraph win["Windows Server"]
    agent["Agent<br/>(Windows service)"]
    target["iSCSI Target Server"]
  end
  controller -- "gRPC + mTLS" --> agent
  agent -- "PowerShell" --> target
  node -- "iSCSI" --> target
```

| Component | Runs on | Role |
|---|---|---|
| Controller | Kubernetes (Deployment) | CSI controller service. Asks the agent to create and delete volumes and to allow a node's initiator |
| Node plugin | Every Linux node (DaemonSet) | CSI node service. Logs in with the host's open-iscsi, formats, and mounts |
| Agent | Windows Server (Windows service) | gRPC server that manages the iSCSI Target Server through the `IscsiTarget` PowerShell module |

- **Data path**: data never passes through the controller or the agent. Mounted volumes keep working while either of them is down.
- **One target per volume**: each volume is one VHDX exposed as LUN 0 of its own target, so access control is per volume. A Windows Server is expected to hold about 256 volumes; add servers (backends) to scale out.
- **Coexistence**: the agent only touches resources it created, so the same Windows Server can also serve other iSCSI targets.

## Features

- Dynamic provisioning and deletion of volumes (dynamic or fixed VHDX)
- Attach and detach with per-node access control based on the initiator IQN
- ext4 and xfs file systems, and raw block volumes, with `ReadWriteOnce`
- Online volume expansion
- Capacity reporting (`GetCapacity`), volume listing, and volume statistics for kubelet
- Prometheus metrics from the controller, the node plugin, and the agent
- `csi-winsrv-iscsi orphans`, which reports volumes that no PersistentVolume refers to
- Multiple Windows Servers (backends) and multiple VHDX directories (pools) per server
- Idempotent operations that converge on retry after a partial failure
- Mutual TLS between the controller and the agent, with certificate rotation without restarts
- Optional CHAP and mutual CHAP for iSCSI logins, configured per StorageClass

Planned (see the [milestones](docs/design.md#14-マイルストーン)): snapshots and clones, multipath (M4).

## Requirements

- **Windows Server** with the iSCSI Target Server role (2019, 2022, or 2025 are targeted).
- **Kubernetes** Linux nodes with open-iscsi installed, `iscsid` running, and a unique initiator name on every node.
- **Network**: the nodes reach the Windows Server on 3260/tcp, and the controller reaches the agent (9443/tcp by default). iSCSI traffic is not encrypted, even with CHAP, so keep it on a dedicated storage network.

## Getting started

1. [Set up the agent on Windows Server](docs/setup-windows.md)
2. [Set up the controller and the node plugin on Kubernetes](docs/setup-kubernetes.md)

The CSI driver name is `winsrv-iscsi.csi.in-forest.cloud`. Release artifacts:

| Artifact | Contents |
|---|---|
| `ghcr.io/bear-san/csi-winsrv-iscsi` | Controller image (distroless, amd64 / arm64) |
| `ghcr.io/bear-san/csi-winsrv-iscsi-node` | Node plugin image (Debian slim, amd64 / arm64) |
| `csi-winsrv-iscsi-agent_<version>_windows_amd64.zip` | Agent for Windows Server, on [GitHub Releases](https://github.com/bear-san/csi-winsrv-iscsi/releases) |

## Development

The [design document](docs/design.md) (Japanese) describes the design and its rationale, and [CLAUDE.md](CLAUDE.md) holds the implementation rules.

| Command | What it does |
|---|---|
| `make fmt lint test build` | Format, lint (Linux and Windows), test, and build. Must pass before a change is done |
| `make generate` | Lint and regenerate the agent's gRPC code from `api/agent/v1/agent.proto` |
| `make snapshot` | Build release binaries, archives, and images locally with GoReleaser, without publishing |
| `make release-check` | Validate `.goreleaser.yaml` |
| `make manifests` | Render the Kubernetes manifests |

- **Pinned tools**: golangci-lint and GoReleaser are installed into `bin/` at the versions pinned in the `Makefile`.
- **csi-sanity**: it runs as part of `go test` (`internal/driver/sanity_test.go`).
- **External storage E2E**: [test/e2e/testdriver.yaml](test/e2e/testdriver.yaml) describes the driver for the Kubernetes E2E suite. Create the StorageClass `winsrv-iscsi` first, then run `e2e.test -ginkgo.focus='External.Storage' -storage.testdriver=test/e2e/testdriver.yaml` against the cluster.
- **Agent integration test**: it needs a Windows Server with the iSCSI Target Server role. Run it from an elevated shell:

  ```powershell
  $env:CSI_WINSRV_ISCSI_TEST_DIR = 'D:\csi-test'
  go test -tags integration -run TestIntegration ./internal/agent/targetserver/powershell/
  ```

Releases are published by pushing a tag that matches `v*`.
