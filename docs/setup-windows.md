# Windows Server setup

English | [日本語](setup-windows_ja.md)

This guide installs the agent (`csi-winsrv-iscsi-agent`) on Windows Server and runs it as a Windows service. For the Kubernetes side, see [setup-kubernetes.md](setup-kubernetes.md). The design background is in §7 and §10 of the [design document](design.md) (Japanese).

Run every PowerShell command in **PowerShell started as Administrator**.

## 1. Add the iSCSI Target Server role

```powershell
Install-WindowsFeature FS-iSCSITarget-Server
```

## 2. Place the agent

Download `csi-winsrv-iscsi-agent_<version>_windows_amd64.zip` from [GitHub Releases](https://github.com/bear-san/csi-winsrv-iscsi/releases). The zip contains `csi-winsrv-iscsi-agent.exe` and an example configuration, `agent.example.yaml`.

To try an unreleased version, build it in the repository with one of the following:

- `make build-agent`: builds only `bin/csi-winsrv-iscsi-agent.exe`.
- `make snapshot`: builds the same zip as a release into `dist/`.

You can place the files anywhere. This guide assumes these locations:

| Purpose | Path |
|---|---|
| Executable | `C:\Program Files\csi-winsrv-iscsi\csi-winsrv-iscsi-agent.exe` |
| Configuration | `C:\ProgramData\csi-winsrv-iscsi\agent.yaml` (the default when `--config` is omitted) |
| Certificates | `C:\ProgramData\csi-winsrv-iscsi\tls\` |
| Log | `C:\ProgramData\csi-winsrv-iscsi\agent.log` |

```powershell
New-Item -ItemType Directory -Force 'C:\Program Files\csi-winsrv-iscsi', 'C:\ProgramData\csi-winsrv-iscsi\tls'
Copy-Item .\csi-winsrv-iscsi-agent.exe 'C:\Program Files\csi-winsrv-iscsi\'
```

The agent runs as LocalSystem and manages the iSCSI Target Server with administrator rights. Allow only Administrators and SYSTEM to write to `C:\ProgramData\csi-winsrv-iscsi`.

## 3. Place the certificates

The controller and the agent always communicate over mutual TLS; there is no plaintext mode. Put these three files in `C:\ProgramData\csi-winsrv-iscsi\tls\`:

| File | Contents |
|---|---|
| `server.crt`, `server.key` | The agent's server certificate and private key (PEM). A DNS or IP SAN must contain the name the controller connects with (`serverName` in the controller configuration, or the host part of `endpoint` when it is omitted) |
| `ca.crt` | The CA that issued the controller's client certificate (PEM) |

- The controller sets `caFile` to the CA that issued the agent's server certificate. Both sides may use the same CA.
- A DNS SAN (or URI SAN) of the controller's client certificate must match `allowedClientNames` in the next step. The Common Name is not checked.
- **Rotation**: certificates and keys are read again on every handshake, so replacing the files takes effect for the next connection. If reading fails, the last files that loaded keep being used.

## 4. Write the configuration

Copy `agent.example.yaml` to `C:\ProgramData\csi-winsrv-iscsi\agent.yaml` and edit it. See [deploy/agent/agent.example.yaml](../deploy/agent/agent.example.yaml) for every key and its default.

```yaml
listen: "0.0.0.0:9443"
backend: powershell
tls:
  certFile: 'C:\ProgramData\csi-winsrv-iscsi\tls\server.crt'
  keyFile: 'C:\ProgramData\csi-winsrv-iscsi\tls\server.key'
  clientCAFile: 'C:\ProgramData\csi-winsrv-iscsi\tls\ca.crt'
  allowedClientNames:
    - csi-winsrv-iscsi-controller
iscsi:
  portals:
    - "192.0.2.10:3260"
pools:
  - name: default
    path: 'D:\iSCSIVirtualDisks\csi'
log:
  file: 'C:\ProgramData\csi-winsrv-iscsi\agent.log'
  level: info
```

- **Unknown keys are errors**, so that a misspelled key does not silently fall back to a default.
- **`iscsi.portals`** lists the IP addresses and ports that Kubernetes nodes can reach.
  - Use IP addresses. Nodes find the device by its `/dev/disk/by-path` link, whose name contains the IP address.
  - When omitted, the enabled portals of the iSCSI Target Server are detected, excluding loopback and link-local addresses.
- **`pools`** are directories for VHDX files, dedicated to the agent.
  - They are created at startup.
  - They must be on a local NTFS or ReFS volume (network paths are not supported).
  - The first pool is the default. The StorageClass parameter `pool` selects another one.
  - **Do not rename a pool**, because the pool name is part of the volume ID.
- **`log.file`** is required when running as a service, because the service's standard error is discarded.
- **`metrics`** is optional; see [Metrics](#metrics).

## 5. Check it in the foreground

Before registering the service, start the agent by hand to check the configuration.

```powershell
& 'C:\Program Files\csi-winsrv-iscsi\csi-winsrv-iscsi-agent.exe' run --config C:\ProgramData\csi-winsrv-iscsi\agent.yaml
```

At startup the agent checks the following, and exits with an error if any check fails:

1. The configuration is valid.
2. The iSCSI Target Server role is installed and the `WinTarget` service is running.
3. The portals can be determined.
4. The certificates can be read.

`agent started` in the log means success. Stop it with `Ctrl+C`.

## 6. Register and start the service

```powershell
& 'C:\Program Files\csi-winsrv-iscsi\csi-winsrv-iscsi-agent.exe' install --config C:\ProgramData\csi-winsrv-iscsi\agent.yaml
Start-Service csi-winsrv-iscsi-agent
Get-Service csi-winsrv-iscsi-agent
```

- **Validation**: `install` validates the configuration first and does not register the service if it is invalid.
- **Registration**: the service is named `csi-winsrv-iscsi-agent`, runs as LocalSystem, and starts automatically with the OS.
- **Automatic restart**: after a crash it restarts in 10 seconds. The failure count resets after 24 hours.
- **Where it logs**: starts and stops are also written to the event log (Application, source `csi-winsrv-iscsi-agent`). Detailed logs go to `log.file`.
- **Configuration path**: the `--config` path is stored as an absolute path. Register the service again if you move the configuration file.

## 7. Configure the firewall

Accept the agent port only from the controller, and the iSCSI port only from Kubernetes nodes.

```powershell
New-NetFirewallRule -DisplayName 'csi-winsrv-iscsi agent' -Direction Inbound -Protocol TCP -LocalPort 9443 -RemoteAddress <controller source addresses> -Action Allow
New-NetFirewallRule -DisplayName 'iSCSI target (csi-winsrv-iscsi)' -Direction Inbound -Protocol TCP -LocalPort 3260 -RemoteAddress <node address range> -Action Allow
```

By default, access control relies on IQNs alone. A StorageClass can additionally require CHAP ([setup-kubernetes.md](setup-kubernetes.md#chap)); the agent configures it on each target, so nothing is set up on the Windows Server. CHAP does not encrypt iSCSI traffic, which is therefore expected to stay on a dedicated storage network either way (design document §8).

## Operations

| Task | How |
|---|---|
| Show the version | `csi-winsrv-iscsi-agent.exe version` |
| Change the configuration | Edit `agent.yaml` and run `Restart-Service csi-winsrv-iscsi-agent`. On stop, the agent waits up to 30 seconds for operations in progress |
| Renew certificates | Replace the files; no restart is needed |
| Upgrade | `Stop-Service csi-winsrv-iscsi-agent` → replace the exe → `Start-Service csi-winsrv-iscsi-agent` |
| Remove | `Stop-Service csi-winsrv-iscsi-agent` → `csi-winsrv-iscsi-agent.exe uninstall` |

The agent only touches targets and virtual disks it created (their description starts with the marker `csi-winsrv-iscsi/v1`). Other iSCSI targets on the same Windows Server are left alone.

## Metrics

Set `metrics.listen` to serve Prometheus metrics over plain HTTP at `/metrics`. The endpoint has no authentication, so accept it only from Prometheus in the firewall.

```yaml
metrics:
  listen: "0.0.0.0:9820"
  refreshInterval: 1m
```

```powershell
New-NetFirewallRule -DisplayName 'csi-winsrv-iscsi agent metrics' -Direction Inbound -Protocol TCP -LocalPort 9820 -RemoteAddress <Prometheus address> -Action Allow
```

| Metric | Description |
|---|---|
| `csi_winsrv_iscsi_agent_grpc_requests_total`, `csi_winsrv_iscsi_agent_grpc_request_duration_seconds` | Agent API calls by method (and status code) |
| `csi_winsrv_iscsi_agent_powershell_operation_duration_seconds` | Duration of PowerShell operations by operation and result (`ok`, a failure code such as `NotFound`, or `error`) |
| `csi_winsrv_iscsi_agent_volumes` | Volumes per pool |
| `csi_winsrv_iscsi_agent_pool_available_bytes` | Free space of the drive that holds each pool |
| `csi_winsrv_iscsi_agent_inventory_refresh_errors_total`, `csi_winsrv_iscsi_agent_inventory_last_refresh_timestamp_seconds` | Failures and the last success of reading the two metrics above |

- **Refresh interval**: the volume count and the free space are read from the iSCSI Target Server every `refreshInterval` (default 1 minute), not on every scrape, because each read starts PowerShell.
- **Free space**: it is the free space of the drive (such as `D:\`). A pool in a folder where another volume is mounted reports the drive's value, not the mounted volume's.

## Troubleshooting

| Symptom | What to check |
|---|---|
| Controller operations fail with `UNAVAILABLE` | Whether the service is running, port 9443 is open in the firewall, and the server certificate's SAN matches `serverName` in the controller configuration |
| Connections are rejected | Whether a DNS SAN / URI SAN of the controller's client certificate is in `allowedClientNames`, and `ca.crt` is the CA that issued it |
| `WinTarget service is Stopped` at startup | Start the iSCSI Target service with `Start-Service WinTarget` |
| The service stops right away | The Application event log and errors in `log.file`. Run the agent in the foreground with the `run` subcommand and read the error it prints |
| Nodes cannot log in | Whether port 3260 is open and `iscsi.portals` contains IP addresses the nodes can reach |
