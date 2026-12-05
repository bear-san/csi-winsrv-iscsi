# Kubernetes 側のセットアップ

[English](setup-kubernetes.md) | 日本語

Controller と Node Plugin を Kubernetes クラスタに導入し、PVC からボリュームを使えるようにするまでの手順。Windows Server 側の Agent は [setup-windows_ja.md](setup-windows_ja.md) の手順で先に起動しておく。設計の背景は [design.md](design.md) の §6 と §10 を参照。

## 全体像

| コンポーネント | 種類 | イメージ | 役割 |
|---|---|---|---|
| Controller | Deployment（2 レプリカ） | `ghcr.io/bear-san/csi-winsrv-iscsi` | Agent を呼び、ボリュームの作成・削除とノードへのアクセス許可を行う |
| Node Plugin | DaemonSet（全 Linux ノード） | `ghcr.io/bear-san/csi-winsrv-iscsi-node` | iSCSI ログイン、フォーマット、マウントを行う |

マニフェストは [deploy/kubernetes](../deploy/kubernetes) にあり、Namespace `csi-winsrv-iscsi` に作られる。CSI ドライバ名は `winsrv-iscsi.csi.in-forest.cloud`。

マニフェストは、イメージタグ `v0.1.0` を参照している。このタグのリリースが公開されるまでは、`make snapshot` で作ったイメージを自分のレジストリに push し、kustomize の `images` でタグを差し替える。

用意するものは次のとおり。

1. 各ノードの open-iscsi
2. Controller 用の証明書
3. Controller の設定（Secret）
4. StorageClass

## 1. ノードの前提条件

Node Plugin は、ホストの `iscsiadm` と `iscsid` をそのまま使う。すべての Linux ノードで以下を満たしておく。

- **open-iscsi のインストールと `iscsid` の起動**

  ```bash
  sudo apt-get install -y open-iscsi    # Debian / Ubuntu
  sudo dnf install -y iscsi-initiator-utils   # RHEL 系
  sudo systemctl enable --now iscsid
  ```

- **イニシエータ名（IQN）がクラスタ内で一意であること**。
  - Node Plugin は `/etc/iscsi/initiatorname.iscsi` の IQN をそのままノード ID にし、Windows Server 側のアクセス制御にも使う。
  - VM テンプレートから複製したノードは IQN が重複していることがある。各ノードで値を確認する。
  - 重複していたら作り直して `iscsid` を再起動する。

  ```bash
  cat /etc/iscsi/initiatorname.iscsi
  echo "InitiatorName=$(sudo iscsi-iname)" | sudo tee /etc/iscsi/initiatorname.iscsi
  sudo systemctl restart iscsid
  ```

- **Windows Server への到達性**: ノードから Agent の iSCSI ポータル（既定 3260/tcp）に到達できること。
- **kubelet のルートディレクトリ**: `/var/lib/kubelet` であること。k0s や MicroK8s など別の場所を使うディストリビューションでは、[node.yaml](../deploy/kubernetes/node.yaml) の hostPath と `--kubelet-registration-path` を書き換える。
- **ポート**: Node Plugin は `hostNetwork` で動くため、ノードのポート 9817（メトリクス）、9818、9819（ヘルスチェック）を使う。ほかのプロセスが使っていないこと。

## 2. 証明書を用意する

Controller は Agent に mTLS で接続する。次の 3 つを Secret `csi-winsrv-iscsi-controller-tls` に入れる。

| キー | 内容 |
|---|---|
| `tls.crt`, `tls.key` | Controller のクライアント証明書と秘密鍵。DNS SAN（または URI SAN）に、Agent の `allowedClientNames` にある名前を入れる |
| `ca.crt` | Agent のサーバー証明書を発行した CA |

- Agent 側の `tls.clientCAFile` には、Controller のクライアント証明書を発行した CA を置く。
- 両方を同じプライベート CA で発行すると、管理がもっとも簡単になる。

### cert-manager で発行する場合

プライベート CA の `Issuer`（または `ClusterIssuer`）がある前提で、次のように発行する。CA Issuer が作る Secret には `ca.crt` も入るため、Agent のサーバー証明書を同じ CA で発行していれば、そのまま使える。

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
    - csi-winsrv-iscsi-controller   # Agent の allowedClientNames に書く名前
  usages:
    - client auth
  duration: 2160h
  renewBefore: 360h
  issuerRef:
    kind: ClusterIssuer
    name: <プライベート CA の Issuer>
```

- **更新時の再起動は不要**: Secret はディレクトリとしてマウントしており、Controller はクライアント証明書をハンドシェイクのたびに読み直す。そのため、cert-manager が証明書を更新しても再起動は要らない。
- **CA を入れ替えるときは再起動が必要**: CA だけは起動時に 1 回しか読まない。入れ替えたら Controller を再起動する。

### 手動で作る場合

```bash
kubectl create namespace csi-winsrv-iscsi
kubectl -n csi-winsrv-iscsi create secret generic csi-winsrv-iscsi-controller-tls \
  --from-file=ca.crt=ca.crt --from-file=tls.crt=controller.crt --from-file=tls.key=controller.key
```

## 3. Controller の設定を作る

接続する Agent（backend）を `controller.yaml` に書く。全項目は [deploy/kubernetes/controller-config.example.yaml](../deploy/kubernetes/controller-config.example.yaml) を参照。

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

| 項目 | 説明 |
|---|---|
| `name` | backend 名。小文字・数字・ハイフンで 1〜20 文字。StorageClass の `backend` パラメータで参照する。**volume_id に埋め込まれるため、運用開始後に変えてはいけない** |
| `endpoint` | Agent の `host:port` |
| `serverName` | Agent のサーバー証明書の SAN にある名前。省略時は `endpoint` のホスト部 |
| `tls` | 前の手順の Secret のマウント先（`/etc/csi-winsrv-iscsi/tls/`）のまま変えない |
| `portals` | ノードがログインする iSCSI ポータル（`IP:port`）。空なら Agent が報告する値を使う。Windows Server が複数のネットワークを持ち、ノードから届くアドレスが Agent の自動検出と違う場合に指定する。IP アドレスのみ指定できる |

- **複数台のとき**: Windows Server が複数台あるときは、`backends` に Agent ごとの項目を並べる。
- **未知のキー**: 未知のキーはエラーになり、Controller が起動しない。
- **設定の反映**: 設定ファイルは起動時にだけ読む。変更したら Controller を再起動する。

Secret として登録する。

```bash
kubectl -n csi-winsrv-iscsi create secret generic csi-winsrv-iscsi-controller-config \
  --from-file=controller.yaml=controller.yaml
```

## 4. ドライバを導入する

```bash
kubectl apply -k deploy/kubernetes
```

作られるもの:

- Namespace `csi-winsrv-iscsi`（Pod Security は `privileged`。Node Plugin が特権コンテナとホストの名前空間を使うため）
- CSIDriver `winsrv-iscsi.csi.in-forest.cloud`
- Controller の ServiceAccount と RBAC
- Controller の Deployment（external-provisioner、external-attacher、external-resizer、livenessprobe を含む）
- Node Plugin の DaemonSet（node-driver-registrar、livenessprobe を含む）

起動を確認する。

```bash
kubectl -n csi-winsrv-iscsi get pods
kubectl get csinode -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.spec.drivers[*].nodeID}{"\n"}{end}'
```

各ノードの CSINode に、そのノードの IQN がノード ID として登録されていれば、Node Plugin は正常に動いている。

## 5. StorageClass を作る

[deploy/kubernetes/storageclass.example.yaml](../deploy/kubernetes/storageclass.example.yaml) をもとに作る。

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

| パラメータ | 必須 | 説明 |
|---|---|---|
| `backend` | ○ | Controller 設定の backend 名 |
| `pool` | | Agent 設定のプール名。省略時は Agent の先頭のプール |
| `vhdType` | | `dynamic`（既定。使った分だけ大きくなる）または `fixed`（作成時に全容量を確保してゼロ埋めするため、作成に時間がかかる） |
| `csi.storage.k8s.io/fstype` | | `ext4`（既定）または `xfs` |

- **パラメータの検証**: これ以外のパラメータを書くと、PVC の作成が `InvalidArgument` で失敗する。`csi.storage.k8s.io/` で始まるものは例外で、サイドカーが付けるため無視する。
- **アクセスモード**: `ReadWriteOnce` だけ使える。`ReadWriteMany`、`ReadOnlyMany` などの複数ノードのモードと、`ReadWriteOncePod` には対応しない。
- **ボリュームモード**: ファイルシステムのボリュームと raw ブロック（`volumeMode: Block`）の両方が使える。
- **容量の単位**: 容量は MiB 単位に切り上げる。最小は 4 MiB、指定がなければ 1 GiB。上限は Agent の `limits.maxVolumeSizeBytes`。
- **拡張**: `allowVolumeExpansion: true` のとき、PVC の `resources.requests.storage` を増やすと拡張できる。Windows Server 側で VHDX が大きくなり、ノードがセッションを再スキャンしてファイルシステムを広げる。Pod が使用中でもよい。縮小はできない。

### CHAP

CHAP を使わない場合、ターゲットは許可された IQN を名乗るイニシエータなら誰でも受け入れる。IQN は簡単に詐称できる。CHAP を必須にするには、資格情報を Secret に入れて StorageClass で指定する。

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: winsrv-iscsi-chap
  namespace: csi-winsrv-iscsi
type: Opaque
stringData:
  node.session.auth.username: k8s-nodes
  node.session.auth.password: <12〜16 文字>
  # 任意: 相互 CHAP。ターゲットもノードに対して自身を証明する。
  node.session.auth.username_in: winsrv01
  node.session.auth.password_in: <12〜16 文字。上と異なる値>
```

```yaml
parameters:
  csi.storage.k8s.io/controller-publish-secret-name: winsrv-iscsi-chap
  csi.storage.k8s.io/controller-publish-secret-namespace: csi-winsrv-iscsi
  csi.storage.k8s.io/node-stage-secret-name: winsrv-iscsi-chap
  csi.storage.k8s.io/node-stage-secret-namespace: csi-winsrv-iscsi
```

- **2 組のキーには同じ Secret を指定する**。attacher が Controller に渡してターゲットに CHAP が設定され、kubelet が Node Plugin に渡してその資格情報でログインする。
- **値**: ユーザー名は 1〜223 文字、パスワードは 12〜16 文字の印字可能な ASCII で、どちらも空白は使えない。相互 CHAP のパスワードは一方向のものと別の値にする。満たさなければ `InvalidArgument` で失敗する。
- **資格情報を分ける**: Secret 名には `${pvc.namespace}` などのテンプレートが使えるので、名前空間ごとに別の資格情報にできる。
- **既存のボリューム**: StorageClass のパラメータは作成時に PersistentVolume へ写されるため、CHAP を追加する前に作ったボリュームは CHAP なしのまま動き続ける。
- **パスワードの変更**: ボリュームを使う Pod がないときに Secret を書き換える。新しい値は次のアタッチから使われる。ログイン済みのセッションはそのまま動くが、ターゲットだけが新しいパスワードになった後で再接続すると、ノードは古い値を使うため失敗する。
- **暗号化**: CHAP はログインを認証するだけで iSCSI の通信は暗号化しないので、ストレージ用のネットワークで使う。

## 6. 動作を確認する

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

次のことが確認できれば成功。

- **PVC**: PVC が `Bound` になり、Windows Server 側に `pvc-<uuid>` のターゲットと VHDX ができている。
- **Pod**: Pod が `Running` になり、ノードで `sudo iscsiadm -m session` にそのターゲットが出ている。

Pod と PVC を削除すると、ノードのログアウト、アクセス許可の解除、ターゲットと VHDX の削除がこの順に行われる。

## 7. メトリクス

Controller はポート 9810、Node Plugin は各ノードのポート 9817 で Prometheus のメトリクスを公開する（`--metrics-address`。どちらのコンテナもポート名は `metrics`）。PodMonitor や独自の scrape 設定で収集する。

| メトリクス | 内容 |
|---|---|
| `csi_winsrv_iscsi_controller_grpc_requests_total`、`csi_winsrv_iscsi_node_grpc_requests_total` | メソッドとステータスコードごとの CSI 呼び出し数 |
| `csi_winsrv_iscsi_controller_grpc_request_duration_seconds`、`csi_winsrv_iscsi_node_grpc_request_duration_seconds` | メソッドごとの CSI 呼び出しの所要時間 |

Go ランタイムとプロセスのメトリクスも出る。Agent のメトリクスは [setup-windows_ja.md](setup-windows_ja.md#メトリクス) を参照。

## 8. 孤児ボリュームを探す

PersistentVolume を手で消した場合などに、Windows Server 側にボリュームが残ることがある。`csi-winsrv-iscsi orphans` は、全 backend のボリュームと PersistentVolume を突き合わせ、食い違いを両方向とも表示する。読み取りだけを行い、削除はしない（判断は管理者に任せる）。

設定と証明書がそろっている Controller の Pod の中で実行する。

```bash
kubectl get pv -o json | kubectl -n csi-winsrv-iscsi exec -i deploy/csi-winsrv-iscsi-controller -c csi-winsrv-iscsi -- \
  csi-winsrv-iscsi orphans --config=/etc/csi-winsrv-iscsi/config/controller.yaml
```

- **ORPHANED VOLUME**: このドライバのどの PersistentVolume からも参照されていない Agent 上のボリューム。使われていないことを確かめてから、Windows Server でターゲットと VHDX を削除する。
- **PERSISTENT VOLUME**: ボリュームが見つからない PersistentVolume と、その理由。
- **対象外**: 作成が途中で止まったもの（ターゲットのない VHDX など）は Agent の一覧に出ないため、表示されない。

## トラブルシューティング

ログは Controller の `csi-winsrv-iscsi` コンテナ、Node Plugin の `csi-winsrv-iscsi` コンテナ、各サイドカーに JSON で出る。詳しく見るときは、ドライバの引数に `--log-level=debug` を付ける（リクエスト内容もシークレットを除いて出力される）。

| 症状 | 確認すること |
|---|---|
| Controller が起動しない | Secret `csi-winsrv-iscsi-controller-config` と `csi-winsrv-iscsi-controller-tls` があるか。`controller.yaml` に未知のキーや誤りがないか（`kubectl logs` に理由が出る） |
| PVC が `Pending` のまま（`Unavailable`） | Controller から Agent の `endpoint` に到達できるか。Windows のファイアウォールで Controller からの接続を許可しているか |
| PVC が `Pending` のまま（TLS エラー） | `serverName`（または `endpoint` のホスト部）が Agent のサーバー証明書の SAN にあるか。`ca.crt` が Agent の証明書を発行した CA か。Controller の証明書の SAN が Agent の `allowedClientNames` にあるか |
| PVC が `Pending` のまま（`InvalidArgument`） | StorageClass の `backend` が Controller 設定にあるか。`pool` が Agent 設定にあるか。未知のパラメータを書いていないか |
| Pod が `ContainerCreating` のまま（attach で失敗） | 別のノードに公開済み（`FailedPrecondition`）でないか。古い VolumeAttachment が残っていないか |
| Pod が `ContainerCreating` のまま（mount で失敗） | ノードで `iscsid` が動いているか。ノードからポータル（3260/tcp）に届くか。ポータルが IP アドレスか |
| Pod が `ContainerCreating` のまま（ログインが認証エラーで失敗） | StorageClass の controller-publish と node-stage の secrets に同じ CHAP の Secret を指定しているか。Controller の `csi-winsrv-iscsi` が CHAP について `FailedPrecondition`（CHAP に対応していない古い Agent）を返していないか |
| Node Plugin が起動しない | ノードに `/etc/iscsi/initiatorname.iscsi` があり、正しい IQN（128 バイト以下）が書かれているか |
| 2 台目のノードで同じボリュームが使えない | IQN がノード間で重複していないか（Windows 側では同じノードに見える） |
