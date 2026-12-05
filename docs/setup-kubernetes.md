# Kubernetes setup

English | [日本語](setup-kubernetes_ja.md)

This guide installs the controller and the node plugin in a Kubernetes cluster so that PVCs can use volumes. Start the agent on Windows Server first, following [setup-windows.md](setup-windows.md). The design background is in §6 and §10 of the [design document](design.md) (Japanese).

## Overview

| Component | Kind | Image | Role |
|---|---|---|---|
| Controller | Deployment (2 replicas) | `ghcr.io/bear-san/csi-winsrv-iscsi` | Calls the agent to create and delete volumes and to grant nodes access |
| Node plugin | DaemonSet (every Linux node) | `ghcr.io/bear-san/csi-winsrv-iscsi-node` | Logs in over iSCSI, formats, and mounts |

The manifests are in [deploy/kubernetes](../deploy/kubernetes) and install into the namespace `csi-winsrv-iscsi`. The CSI driver name is `winsrv-iscsi.csi.in-forest.cloud`.

The manifests reference the image tag `v0.1.0`. Until that release is published, push images built with `make snapshot` to your own registry and replace the tag with kustomize `images`.

You need to prepare:

1. open-iscsi on every node
2. A certificate for the controller
3. The controller configuration (a Secret)
4. A StorageClass

## 1. Node prerequisites

The node plugin uses the host's `iscsiadm` and `iscsid`. Every Linux node must meet the following.

- **open-iscsi is installed and `iscsid` is running**

  ```bash
  sudo apt-get install -y open-iscsi    # Debian / Ubuntu
  sudo dnf install -y iscsi-initiator-utils   # RHEL family
  sudo systemctl enable --now iscsid
  ```

- **The initiator name (IQN) is unique in the cluster.**
  - The node plugin uses the IQN in `/etc/iscsi/initiatorname.iscsi` as the node ID, and the Windows Server uses it for access control.
  - Nodes cloned from a VM template may share an IQN. Check the value on each node.
  - If it is duplicated, generate a new one and restart `iscsid`.

  ```bash
  cat /etc/iscsi/initiatorname.iscsi
  echo "InitiatorName=$(sudo iscsi-iname)" | sudo tee /etc/iscsi/initiatorname.iscsi
  sudo systemctl restart iscsid
  ```

- **Windows Server is reachable**: nodes can reach the agent's iSCSI portals (3260/tcp by default).
- **kubelet root directory**: it is `/var/lib/kubelet`. On distributions that use another location, such as k0s or MicroK8s, change the hostPath volumes and `--kubelet-registration-path` in [node.yaml](../deploy/kubernetes/node.yaml).
- **Ports**: the node plugin runs with `hostNetwork` and uses ports 9817 (metrics), 9818, and 9819 (health checks) on the node. Nothing else may use them.

## 2. Prepare the certificate

The controller connects to the agent over mutual TLS. Put these three keys in the Secret `csi-winsrv-iscsi-controller-tls`:

| Key | Contents |
|---|---|
| `tls.crt`, `tls.key` | The controller's client certificate and private key. A DNS SAN (or URI SAN) must contain a name listed in the agent's `allowedClientNames` |
| `ca.crt` | The CA that issued the agent's server certificate |

- The agent's `tls.clientCAFile` holds the CA that issued the controller's client certificate.
- Issuing both from the same private CA is the simplest to manage.

### With cert-manager

Given an `Issuer` (or `ClusterIssuer`) for your private CA, issue the certificate as below. The Secret a CA issuer creates also contains `ca.crt`, which works as is when the agent's server certificate comes from the same CA.

```yaml
apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  name: csi-winsrv-iscsi-controller
  namespace: csi-winsrv-iscsi
spec:
  secretName: csi-winsrv-iscsi-controller-tls
  commonName: csi-winsrv-iscsi-controller
  dnsNames:
    - csi-winsrv-iscsi-controller   # the name in the agent's allowedClientNames
  usages:
    - client auth
  duration: 2160h
  renewBefore: 360h
  issuerRef:
    kind: ClusterIssuer
    name: <issuer of your private CA>
```

- **Renewal needs no restart**: the Secret is mounted as a directory and the controller reads the client certificate again on every handshake.
- **Replacing the CA needs a restart**: the CA is read only once at startup, so restart the controller after replacing it.

### By hand

```bash
kubectl create namespace csi-winsrv-iscsi
kubectl -n csi-winsrv-iscsi create secret generic csi-winsrv-iscsi-controller-tls \
  --from-file=ca.crt=ca.crt --from-file=tls.crt=controller.crt --from-file=tls.key=controller.key
```

## 3. Write the controller configuration

List the agents (backends) in `controller.yaml`. See [deploy/kubernetes/controller-config.example.yaml](../deploy/kubernetes/controller-config.example.yaml) for every key.

```yaml
backends:
  - name: winsrv01
    endpoint: winsrv01.example.internal:9443
    # serverName: winsrv01.example.internal
    tls:
      caFile: /etc/csi-winsrv-iscsi/tls/ca.crt
      certFile: /etc/csi-winsrv-iscsi/tls/tls.crt
      keyFile: /etc/csi-winsrv-iscsi/tls/tls.key
    portals: []
```

| Key | Description |
|---|---|
| `name` | Backend name: 1 to 20 lowercase letters, digits, or hyphens. The StorageClass parameter `backend` refers to it. **It is part of the volume ID, so never change it once in use** |
| `endpoint` | `host:port` of the agent |
| `serverName` | A name in the SAN of the agent's server certificate. Defaults to the host part of `endpoint` |
| `tls` | Keep the mount path of the Secret from the previous step (`/etc/csi-winsrv-iscsi/tls/`) |
| `portals` | iSCSI portals (`IP:port`) the nodes log in through. When empty, the portals the agent reports are used. Set them when the Windows Server has several networks and the address nodes can reach differs from what the agent detects. IP addresses only |

- **Several servers**: list one entry per agent under `backends`.
- **Unknown keys**: they are errors, and the controller does not start.
- **Applying changes**: the file is read only at startup. Restart the controller after changing it.

Register it as a Secret:

```bash
kubectl -n csi-winsrv-iscsi create secret generic csi-winsrv-iscsi-controller-config \
  --from-file=controller.yaml=controller.yaml
```

## 4. Install the driver

```bash
kubectl apply -k deploy/kubernetes
```

This creates:

- The namespace `csi-winsrv-iscsi` (Pod Security `privileged`, because the node plugin uses privileged containers and host namespaces)
- The CSIDriver `winsrv-iscsi.csi.in-forest.cloud`
- The controller's ServiceAccount and RBAC
- The controller Deployment (with external-provisioner, external-attacher, external-resizer, and livenessprobe)
- The node plugin DaemonSet (with node-driver-registrar and livenessprobe)

Check that everything started:

```bash
kubectl -n csi-winsrv-iscsi get pods
kubectl get csinode -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.spec.drivers[*].nodeID}{"\n"}{end}'
```

The node plugin works when each node's CSINode has the node's IQN as its node ID.

## 5. Create a StorageClass

Start from [deploy/kubernetes/storageclass.example.yaml](../deploy/kubernetes/storageclass.example.yaml).

```yaml
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: winsrv-iscsi
provisioner: winsrv-iscsi.csi.in-forest.cloud
parameters:
  backend: winsrv01
  pool: default
  vhdType: dynamic
  csi.storage.k8s.io/fstype: ext4
reclaimPolicy: Delete
volumeBindingMode: Immediate
allowVolumeExpansion: true
```

| Parameter | Required | Description |
|---|---|---|
| `backend` | Yes | A backend name from the controller configuration |
| `pool` | | A pool name from the agent configuration. Defaults to the agent's first pool |
| `vhdType` | | `dynamic` (default; grows as it is used) or `fixed` (allocates and zeroes the whole size at creation, which takes time) |
| `csi.storage.k8s.io/fstype` | | `ext4` (default) or `xfs` |

- **Parameter validation**: any other parameter makes PVC creation fail with `InvalidArgument`. Parameters starting with `csi.storage.k8s.io/` are the exception; the sidecars add them, so they are ignored.
- **Access modes**: only `ReadWriteOnce`. Multi-node modes such as `ReadWriteMany` and `ReadOnlyMany`, and `ReadWriteOncePod`, are not supported.
- **Volume mode**: both file system volumes and raw block volumes (`volumeMode: Block`).
- **Size**: rounded up to a MiB. The minimum is 4 MiB and the default is 1 GiB. The maximum is the agent's `limits.maxVolumeSizeBytes`.
- **Expansion**: with `allowVolumeExpansion: true`, raise the PVC's `resources.requests.storage`. The VHDX grows on the Windows Server, and the node rescans the session and grows the file system, also while a Pod uses the volume. Volumes cannot shrink.

### CHAP

Without CHAP, a target accepts any initiator that presents an allowed IQN, and IQNs are easy to fake. To require CHAP, put the credentials in a Secret and name it in the StorageClass:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: winsrv-iscsi-chap
  namespace: csi-winsrv-iscsi
type: Opaque
stringData:
  node.session.auth.username: k8s-nodes
  node.session.auth.password: <12 to 16 characters>
  # Optional: mutual CHAP, where the target proves itself to the node too.
  node.session.auth.username_in: winsrv01
  node.session.auth.password_in: <12 to 16 characters, different from the one above>
```

```yaml
parameters:
  csi.storage.k8s.io/controller-publish-secret-name: winsrv-iscsi-chap
  csi.storage.k8s.io/controller-publish-secret-namespace: csi-winsrv-iscsi
  csi.storage.k8s.io/node-stage-secret-name: winsrv-iscsi-chap
  csi.storage.k8s.io/node-stage-secret-namespace: csi-winsrv-iscsi
```

- **Both pairs of keys name the same Secret.** The attacher passes it to the controller, which sets CHAP on the target. Kubelet passes it to the node plugin, which logs in with it.
- **Values**: user names are 1 to 223 printable ASCII characters, and passwords 12 to 16, both without spaces. Mutual CHAP needs a password that differs from the one-way password. Anything else fails with `InvalidArgument`.
- **Separate credentials**: the Secret name may use templates such as `${pvc.namespace}`, which gives each namespace its own credentials.
- **Existing volumes**: StorageClass parameters are copied into each PersistentVolume when it is created, so volumes created before CHAP was added keep working without it.
- **Changing the password**: edit the Secret while no Pod uses the volume. The new value takes effect at the next attach. A session that is already logged in keeps working, but if it reconnects after the target got the new password, the node still uses the old one and fails.
- **Encryption**: CHAP authenticates logins but does not encrypt iSCSI traffic, so keep it on a storage network.

## 6. Check that it works

```yaml
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: winsrv-iscsi-test
spec:
  storageClassName: winsrv-iscsi
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 1Gi
---
apiVersion: v1
kind: Pod
metadata:
  name: winsrv-iscsi-test
spec:
  containers:
    - name: app
      image: busybox:1.37
      command: ["sh", "-c", "echo hello > /data/hello && sleep 3600"]
      volumeMounts:
        - name: data
          mountPath: /data
  volumes:
    - name: data
      persistentVolumeClaim:
        claimName: winsrv-iscsi-test
```

It works when:

- **PVC**: the PVC becomes `Bound`, and a `pvc-<uuid>` target and VHDX exist on the Windows Server.
- **Pod**: the Pod becomes `Running`, and `sudo iscsiadm -m session` on the node lists the target.

Deleting the Pod and the PVC logs the node out, revokes its access, and deletes the target and the VHDX, in that order.

## 7. Metrics

The controller serves Prometheus metrics on port 9810 and the node plugin on port 9817 of each node (`--metrics-address`; both containers name the port `metrics`). Scrape them with a PodMonitor or your own scrape configuration.

| Metric | Description |
|---|---|
| `csi_winsrv_iscsi_controller_grpc_requests_total`, `csi_winsrv_iscsi_node_grpc_requests_total` | CSI calls by method and status code |
| `csi_winsrv_iscsi_controller_grpc_request_duration_seconds`, `csi_winsrv_iscsi_node_grpc_request_duration_seconds` | Duration of CSI calls by method |

Go runtime and process metrics are served too. The agent has its own metrics; see [setup-windows.md](setup-windows.md#metrics).

## 8. Find orphaned volumes

A volume can be left on the Windows Server when, for example, its PersistentVolume was removed by hand. `csi-winsrv-iscsi orphans` compares the volumes of every backend with the PersistentVolumes and prints both kinds of mismatch. It only reads; deleting is up to you.

Run it in the controller Pod, which has the configuration and the certificates:

```bash
kubectl get pv -o json | kubectl -n csi-winsrv-iscsi exec -i deploy/csi-winsrv-iscsi-controller -c csi-winsrv-iscsi -- \
  csi-winsrv-iscsi orphans --config=/etc/csi-winsrv-iscsi/config/controller.yaml
```

- **ORPHANED VOLUME**: a volume on an agent that no PersistentVolume of this driver refers to. Check that nothing uses it, then delete the target and the VHDX on the Windows Server.
- **PERSISTENT VOLUME**: a PersistentVolume whose volume was not found, with the reason.
- **Not covered**: a volume whose creation stopped halfway (a VHDX without a target, for example) is not listed by the agent, so it does not appear.

## Troubleshooting

The controller's `csi-winsrv-iscsi` container, the node plugin's `csi-winsrv-iscsi` container, and each sidecar log JSON to standard output. For details, add `--log-level=debug` to the driver's arguments (requests are logged too, with secrets removed).

| Symptom | What to check |
|---|---|
| The controller does not start | Whether the Secrets `csi-winsrv-iscsi-controller-config` and `csi-winsrv-iscsi-controller-tls` exist, and `controller.yaml` has no unknown keys or mistakes (`kubectl logs` shows the reason) |
| The PVC stays `Pending` (`Unavailable`) | Whether the controller can reach the agent's `endpoint`, and the Windows firewall accepts connections from the controller |
| The PVC stays `Pending` (TLS errors) | Whether `serverName` (or the host part of `endpoint`) is in the SAN of the agent's server certificate, `ca.crt` is the CA that issued it, and the SAN of the controller's certificate is in the agent's `allowedClientNames` |
| The PVC stays `Pending` (`InvalidArgument`) | Whether the StorageClass `backend` exists in the controller configuration, `pool` exists in the agent configuration, and no unknown parameter is set |
| The Pod stays `ContainerCreating` (attach fails) | Whether the volume is published to another node (`FailedPrecondition`), or a stale VolumeAttachment remains |
| The Pod stays `ContainerCreating` (mount fails) | Whether `iscsid` runs on the node, the node can reach the portal (3260/tcp), and the portal is an IP address |
| The Pod stays `ContainerCreating` (login fails with an authorization failure) | Whether the StorageClass names the same CHAP Secret for both the controller-publish and the node-stage secrets, and the controller's `csi-winsrv-iscsi` reports no `FailedPrecondition` about CHAP (an agent too old for CHAP) |
| The node plugin does not start | Whether `/etc/iscsi/initiatorname.iscsi` exists on the node and holds a valid IQN of at most 128 bytes |
| A second node cannot use the same volume | Whether nodes share an IQN (the Windows Server sees them as the same node) |
