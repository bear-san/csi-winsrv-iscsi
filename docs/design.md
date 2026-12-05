# csi-winsrv-iscsi Design Doc

| | |
|---|---|
| ステータス | Draft（レビュー待ち） |
| 作成日 | 2026-12-02 |
| 対象 | v1（初期リリース）までの設計 |

## 1. 概要

`csi-winsrv-iscsi` は、Windows Server の **iSCSI Target Server** をバックエンドストレージとして利用する CSI (Container Storage Interface) ドライバである。PV が作成されると Windows Server 上に iSCSI ターゲットと仮想ディスク (VHDX) をプロビジョニングし、Pod がスケジュールされたノードから iSCSI でアタッチしてマウントする。

コンポーネントは次の 3 つで、すべて Go で実装する。

| コンポーネント | 稼働場所 | 役割 |
|---|---|---|
| **Controller** | Kubernetes クラスタ内 (Deployment) | CSI Controller Service。Agent を呼び出してボリュームの作成・削除・アクセス許可を行う |
| **Node Plugin** | Kubernetes の各ノード (DaemonSet) | CSI Node Service。iSCSI ログイン、フォーマット、マウントを行う |
| **Agent** | Windows Server (Windows サービス) | Controller からの要求を受け、iSCSI Target Server を操作する gRPC サーバー |

## 2. 目標と非目標

### 2.1 目標 (v1)

- 動的プロビジョニング: PVC 作成 → VHDX + iSCSI ターゲット作成、PVC 削除 → それらの削除
- ノードへのアタッチ／デタッチ（iSCSI ログイン／ログアウト）と、ノード単位のアクセス制御
- ファイルシステムボリューム (ext4 / xfs) と raw ブロックボリューム
- アクセスモード: `ReadWriteOnce` / `ReadOnlyOnce` 相当（単一ノード）
- オンラインでのボリューム拡張
- すべての操作が冪等で、途中失敗からリトライで収束すること
- Controller ⇔ Agent 間通信の相互認証と暗号化 (mTLS)

### 2.2 非目標 (v1 では扱わない)

- スナップショット、クローン（[§14](#14-マイルストーン) の M4 で検討）
- CHAP 認証（M4 で対応。[§8.1](#81-chap-認証m4)）
- マルチパス (MPIO / dm-multipath)
- 複数ノードからの同時アタッチ (`ReadWriteMany` / `ReadOnlyMany`)
- Windows ノード上の Pod からの利用（Node Plugin は Linux のみ）
- フェールオーバークラスター構成の iSCSI Target Server（スタンドアロンのみ）
- トポロジ対応（全ノードが全バックエンドに到達できる前提）

## 3. 調査結果

設計に影響する事実を整理する。「要検証」としたものは公式ドキュメントに記載がなく、実機確認が必要な項目（[§16.1](#161-要実機検証事項) に一覧）。

### 3.1 Windows Server iSCSI Target Server

**操作手段**: PowerShell の `IscsiTarget` モジュール（26 cmdlet）。内部的には WMI (`root\wmi` の `WT_*` クラス) を使用している。主に使うのは以下。

| 操作 | cmdlet | 設計上の注意点 |
|---|---|---|
| 仮想ディスク作成 | `New-IscsiVirtualDisk -Path -SizeBytes` | **`.vhdx` のみ**。既定は容量可変 (dynamic)。`-UseFixed` で固定。固定はゼロクリアが走り時間がかかる（`-DoNotClearData` は旧データ露出のため非推奨）。既存パスを指定するとエラー |
| 仮想ディスク削除 | `Remove-IscsiVirtualDisk` | **オブジェクトのみ削除し、VHDX ファイルは残る**。ファイル削除は Agent が自分で行う必要がある |
| 仮想ディスク拡張 | `Resize-IscsiVirtualDisk -SizeBytes` | VHDX は**オンラインのままリサイズ可能**。ただしイニシエータ側は自動では認識しない（再スキャンが必要） |
| ターゲット作成 | `New-IscsiServerTarget -TargetName` | `-InitiatorIds` は任意。未指定ならどのイニシエータも接続できない |
| ターゲット設定 | `Set-IscsiServerTarget` | `-InitiatorIds`（`IQN:<iqn>` / `IPAddress:` / `DNSName:` / `MACAddress:` 形式）、`-EnableChap` / `-Chap`、`-TargetIqn`、`-Description`、`-Enable` |
| マッピング | `Add-` / `Remove-IscsiVirtualDiskTargetMapping` | ターゲットと仮想ディスクを LUN として紐付ける |
| スナップショット | `Checkpoint-IscsiVirtualDisk` / `Export-IscsiVirtualDiskSnapshot` | VSS ベース。エクスポートすると読み取り専用の仮想ディスクとして公開できる |

**スケーラビリティ上限**（[公式ドキュメント](https://learn.microsoft.com/en-us/windows-server/storage/iscsi/iscsi-target-server-limits)。Windows Server 2016 までを前提とした記述で、以降のバージョンでの値は要検証）:

| 項目 | 上限 | 強制 |
|---|---|---|
| サーバーあたりのターゲット数 | **256** | テスト済み上限（強制なし） |
| サーバーあたりの仮想ディスク数 | **512** | テスト済み上限（強制なし） |
| ターゲットあたりの仮想ディスク (LUN) 数 | 256 | 強制 |
| ターゲットあたりの同時セッション数 | 544 | 記載が矛盾 |
| 仮想ディスクあたりのスナップショット数 | 512 | 強制 |
| VHDX 最大サイズ | 64 TB | 強制 |
| ポータル (IP アドレス) 数 | 64 | 強制 |

**その他の制約**:

- **Unmap 非対応**。dynamic VHDX は使用に応じて拡大するが、ゲスト側で `fstrim` しても縮小しない。
- LU のクローン、書き込み可能スナップショットは非対応。差分 (differencing) VHDX は使えるが、差分ディスクのスナップショットは取れない。
- 仮想ディスクの配置先は NTFS / ReFS のローカルボリュームのみ（ネットワークパス、圧縮・スパースフォルダは不可）。
- セッションあたりのコネクション数は 1（MC/S 非対応）、MPIO は対応。

### 3.2 CSI 仕様

調査時点の最新は **v1.14.0**。設計に関わる規定:

- `node_id` は最大 256 バイト（後方互換のため 128 バイト以下を推奨）。その他の文字列フィールドは原則 128 バイト、`map<string,string>` は 4 KiB。
- `NodeUnstageVolumeRequest` に含まれるのは `volume_id` と `staging_target_path` **のみ**。`publish_context` も `volume_context` も渡されないため、ログアウトに必要な接続情報は Node Plugin 側で永続化しておく必要がある。
- 同一ボリュームに対する操作が進行中の場合は `ABORTED` を返す（呼び出し側が指数バックオフでリトライ）。
- `CreateVolume`: 同名で非互換なボリュームが既にあれば `ALREADY_EXISTS`。
- `ControllerPublishVolume`: MULTI_NODE でないボリュームが別ノードに公開済みなら `FAILED_PRECONDITION`。

### 3.3 Linux ノード側 (open-iscsi) と先行事例

- [kubernetes-csi/csi-driver-iscsi](https://github.com/kubernetes-csi/csi-driver-iscsi) は Alpha で、既存ターゲットへの接続のみ（動的プロビジョニングなし）。コンテナ内の `iscsiadm` は使わず、ホストのルートを `/host` にマウントして **`chroot /host iscsiadm`** でホスト側のバイナリを実行する。`hostNetwork: true` と `privileged: true` が必須（iscsid との通信に使う抽象 UNIX ソケットがネットワーク名前空間に紐づくため）。
- [democratic-csi](https://github.com/democratic-csi/democratic-csi) は同様に `nsenter` でホストの `iscsiadm` を実行する方式を持つ。
- [kubernetes-csi/csi-lib-iscsi](https://github.com/kubernetes-csi/csi-lib-iscsi) は `iscsiadm` のラッパーライブラリだが、タグ付きリリースが存在しない。

いずれもホスト側に open-iscsi (`iscsid`) がインストール・起動済みであることを前提としている。本ドライバもこれに倣う。

## 4. アーキテクチャ

```mermaid
flowchart LR
  subgraph k8s["Kubernetes クラスタ"]
    subgraph ctrl["Controller Pod (Deployment)"]
      sidecars["external-provisioner<br/>external-attacher<br/>external-resizer"]
      controller["csi-winsrv-iscsi<br/>controller"]
      sidecars -- "CSI gRPC (UDS)" --> controller
    end
    subgraph node["各ノード (DaemonSet)"]
      kubelet["kubelet"]
      nodeplugin["csi-winsrv-iscsi<br/>node"]
      iscsid["ホストの iscsid"]
      kubelet -- "CSI gRPC (UDS)" --> nodeplugin
      nodeplugin -- "chroot /host iscsiadm" --> iscsid
    end
  end
  subgraph win["Windows Server"]
    agent["csi-winsrv-iscsi-agent<br/>(Windows サービス)"]
    target["iSCSI Target Server"]
    vhdx[("VHDX ファイル")]
    agent -- "PowerShell<br/>IscsiTarget モジュール" --> target
    target --- vhdx
  end
  controller -- "gRPC + mTLS<br/>(制御プレーン)" --> agent
  iscsid -- "iSCSI 3260/tcp<br/>(データプレーン)" --> target
```

ポイント:

- **制御プレーン**（Controller → Agent）と**データプレーン**（ノード → iSCSI Target Server）は完全に分離する。Agent や Controller が停止しても、マウント済みボリュームの I/O には影響しない。
- Node Plugin は Agent と通信しない。必要な接続情報は Controller が `publish_context` として渡す。
- **状態の正本は Windows Server 上の iSCSI Target Server の構成そのもの**とする。Agent も Controller も独自のデータベースを持たない（ステートレス）。

### 4.1 ボリュームとターゲットの対応: 1 ボリューム = 1 ターゲット

1 つの CSI ボリュームを「VHDX 1 個 + iSCSI ターゲット 1 個 + LUN 0 のマッピング 1 個」で表現する。

```
CSI Volume  pvc-0b5f…            (volume_id: winsrv01/default/pvc-0b5f…)
  ├─ iSCSI Target   TargetName = pvc-0b5f…     InitiatorIds = [アタッチ先ノードの IQN]
  └─ Virtual Disk   D:\iSCSIVirtualDisks\csi\pvc-0b5f….vhdx   → LUN 0
```

採用理由:

- アクセス制御 (InitiatorIds) がボリューム単位になり、`ControllerPublish` / `Unpublish` と 1:1 に対応する。
- ノード側ではアタッチ = ターゲットへのログイン、デタッチ = ログアウトとなり、セッションを他ボリュームと共有しない。LUN の動的な追加・削除に伴う再スキャンや stale デバイスの問題を避けられる。
- 将来 CHAP を導入する際にボリューム単位でシークレットを分けられる。

トレードオフ: **Windows Server 1 台あたりのボリューム数が約 256 に制限される**（テスト済み上限であり強制ではない）。この上限は想定規模に対して許容できることを確認済み（2026-12-02 決定）。これを超える規模が必要になった場合は、バックエンドの Windows Server を増やして対応する（[§5.2](#52-バックエンドとプール)）。「1 ノード = 1 ターゲット」方式との比較は [§15](#15-検討した代替案) を参照。

## 5. データモデル

### 5.1 名前と ID

| 名前 | 定義 | 例 |
|---|---|---|
| ドライバ名 | CSI ドライバ名（[§16.2](#162-未決事項) Q1 で決定） | `winsrv-iscsi.csi.in-forest.cloud` |
| backend | Controller の設定で定義する Agent（= Windows Server）の名前。`[a-z0-9-]{1,20}` | `winsrv01` |
| pool | Agent の設定で定義する VHDX 配置ディレクトリの名前。`[a-z0-9-]{1,20}` | `default` |
| volumeName | Windows 側リソース名。ターゲット名と VHDX ファイル名に使う | `pvc-0b5f…` |
| volume_id | `<backend>/<pool>/<volumeName>` | `winsrv01/default/pvc-0b5f…` |
| node_id | **ノードのイニシエータ IQN そのもの** | `iqn.2004-10.com.ubuntu:01:8f3a…` |

**volumeName の決定規則**: `CreateVolumeRequest.name` が `^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$` に一致すればそのまま使う（Kubernetes の `pvc-<uuid>` はこれに該当）。一致しなければ `csi-` + `sha256(name)` の先頭 32 桁 (hex) とする。いずれも `name` から決定的に導出されるため、`CreateVolume` の冪等性が保たれる。

**node_id を IQN にする理由**: Controller が `ControllerPublishVolume` で受け取った `node_id` を、Kubernetes API を参照することなくそのまま InitiatorIds に設定できる。Controller を CO 非依存・ステートレスに保てる。Node Plugin はホストの `/etc/iscsi/initiatorname.iscsi` から IQN を読み取り、128 バイトを超える場合は起動を失敗させる。

> **前提条件**: 各ノードの IQN はクラスタ内で一意でなければならない。VM テンプレートから複製したノードは IQN が重複していることがあるため、導入手順で確認を求める。

### 5.2 バックエンドとプール

- **backend**: Controller は複数の Agent を設定として持てる。StorageClass の `backend` パラメータで選択する。スケールアウト（256 ボリューム上限への対処）と、用途別のサーバー使い分けを可能にする。
- **pool**: VHDX を置くディレクトリは、StorageClass から任意のパスを指定させず、**Agent 側の設定で名前付きプールとして定義したものだけ**を選べるようにする。Kubernetes 側の権限で Windows Server 上の任意パスを操作できないようにするため。

### 5.3 管理メタデータ

Agent は自分が作成したリソースに目印を付け、**目印のないリソースは操作・削除しない**（同じ Windows Server を他用途の iSCSI ターゲットと共用しても安全にするため）。

- ターゲットと仮想ディスクの `Description` に `csi-winsrv-iscsi/v1 name=<CSI の name>` を記録する。
- 容量、ターゲット IQN、許可済みイニシエータは都度 `Get-IscsiVirtualDisk` / `Get-IscsiServerTarget` から取得する。ターゲット IQN は Windows が自動採番した値を**読み取って使い**、命名規則を仮定しない。

### 5.4 StorageClass パラメータ

```yaml
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: winsrv-iscsi
provisioner: winsrv-iscsi.csi.in-forest.cloud
parameters:
  backend: winsrv01                 # 必須: Controller 設定の backend 名
  pool: default                     # 任意: 既定は Agent 設定の先頭のプール
  vhdType: dynamic                  # 任意: dynamic (既定) | fixed
  csi.storage.k8s.io/fstype: ext4   # 任意: ext4 (既定) | xfs
  # 任意 (M4): CHAP を使う場合に同じ Secret を両方に指定する（§8.1）
  csi.storage.k8s.io/controller-publish-secret-name: winsrv-iscsi-chap
  csi.storage.k8s.io/controller-publish-secret-namespace: csi-winsrv-iscsi
  csi.storage.k8s.io/node-stage-secret-name: winsrv-iscsi-chap
  csi.storage.k8s.io/node-stage-secret-namespace: csi-winsrv-iscsi
allowVolumeExpansion: true
reclaimPolicy: Delete
volumeBindingMode: Immediate
```

### 5.5 コンテキスト

| | 内容 | 備考 |
|---|---|---|
| `volume_context` | `backend`, `pool`（参考情報のみ） | PV に焼き込まれ変更不可のため、接続情報は入れない |
| `publish_context` | `targetIqn`, `portals`（カンマ区切り）, `lun` | アタッチのたびに Agent から最新値を取得するので、ポータル変更に追従できる。ポータルは IP アドレスに限る（ノードは `/dev/disk/by-path` のリンク名でデバイスを特定し、そこには IP アドレスが入るため） |

## 6. CSI RPC 設計

### 6.1 対応する Capability

| サービス | Capability | マイルストーン |
|---|---|---|
| Plugin | `CONTROLLER_SERVICE`, `VolumeExpansion.ONLINE` | M2 / M3 |
| Controller | `CREATE_DELETE_VOLUME`, `PUBLISH_UNPUBLISH_VOLUME` | M2 |
| Controller | `EXPAND_VOLUME`, `GET_CAPACITY`, `LIST_VOLUMES`, `LIST_VOLUMES_PUBLISHED_NODES` | M3 |
| Node | `STAGE_UNSTAGE_VOLUME` | M2 |
| Node | `GET_VOLUME_STATS`, `EXPAND_VOLUME` | M3 |

対応アクセスモードは `SINGLE_NODE_WRITER` と `SINGLE_NODE_READER_ONLY`。`MULTI_NODE_*` は `InvalidArgument` で拒否する。アクセスタイプは `Mount`（ext4 / xfs）と、M3 からは `Block`（raw ブロック）に対応する。

`VolumeExpansion.ONLINE` は、セッションのある仮想ディスクを `Resize-IscsiVirtualDisk` で拡張できる前提で広告している（[§16.1](#161-要実機検証事項) V15）。

### 6.2 全体フロー

```mermaid
sequenceDiagram
  autonumber
  participant P as external-provisioner / attacher
  participant C as Controller
  participant A as Agent (Windows)
  participant K as kubelet
  participant N as Node Plugin
  participant T as iSCSI Target Server

  P->>C: CreateVolume(name, 容量, parameters)
  C->>A: CreateVolume(pool, volumeName, size)
  A->>T: VHDX 作成 → ターゲット作成 → LUN 0 にマップ
  A-->>C: Volume(容量, targetIqn)
  C-->>P: volume_id

  P->>C: ControllerPublishVolume(volume_id, node_id = IQN)
  C->>A: AllowInitiator(volume, IQN)
  A->>T: InitiatorIds に IQN を追加
  C-->>P: publish_context(targetIqn, portals, lun)

  K->>N: NodeStageVolume(publish_context)
  N->>T: iscsiadm ログイン
  N->>N: デバイス出現待ち → mkfs → staging にマウント
  K->>N: NodePublishVolume
  N->>N: staging → Pod のパスへ bind mount
```

削除時はこの逆順（`NodeUnpublish` → `NodeUnstage` → `ControllerUnpublish` → `DeleteVolume`）となる。

### 6.3 Controller Service

| RPC | 処理 |
|---|---|
| `CreateVolume` | パラメータ検証 → 容量を MiB 単位に切り上げ（未指定時 1 GiB。`limit_bytes` だけが 1 GiB 未満で指定されたときは、それ以下の MiB の倍数）→ `Agent.GetVolume` で既存を確認 → なければ `Agent.CreateVolume`。既存の容量が要求範囲内で、`csi_name` と `vhdType` も一致すれば既存を返し、そうでなければ `ALREADY_EXISTS`。切り上げ後の容量が `limit_bytes` を超えるなら `OUT_OF_RANGE` |
| `DeleteVolume` | `Agent.DeleteVolume`。存在しなければ成功を返す（形式の違う `volume_id` も、このドライバが発行したものではないので成功）。アクティブなセッションが残っていれば `FAILED_PRECONDITION`。設定にない backend の `volume_id` は `FAILED_PRECONDITION`（設定ミスで backend を消したときに、成功扱いにしてボリュームを取り残さないため） |
| `ControllerPublishVolume` | `node_id` を IQN として検証（IQN でなければこのドライバのノードではないので `NOT_FOUND`）→ `secrets` から CHAP の資格情報を検証（[§8.1](#81-chap-認証m4)。不正なら `INVALID_ARGUMENT`）→ `Agent.AllowInitiator`（CHAP の資格情報も渡す）。別の IQN が許可済みなら `FAILED_PRECONDITION`（メッセージにその IQN を含める）。同じ IQN が許可済みなら成功（冪等）。応答の CHAP の有効状態が要求と違えば、CHAP を知らない古い Agent なので `FAILED_PRECONDITION` |
| `ControllerUnpublishVolume` | `Agent.DenyInitiator`。ボリュームやイニシエータが存在しなければ成功を返す。`node_id` が空なら、CSI 仕様どおり許可済みのすべての IQN を外す |
| `ControllerExpandVolume` | 容量を `CreateVolume` と同じ規則で切り上げ → `Agent.ExpandVolume`。現在の容量が要求以上なら何もせず現在の容量を返す（冪等）。raw ブロックでもノードでの再スキャンが要るため、常に `node_expansion_required = true` を返す |
| `ValidateVolumeCapabilities` | アクセスモードと fstype の検証のみ |
| `GetCapacity` | `Agent.GetCapacity`（プールのある NTFS ボリュームの空き容量）を `available_capacity` に、Agent の上限・下限を `maximum_volume_size` / `minimum_volume_size` にする。動的 VHDX は書き込みに応じて伸びるため、空き容量は控えめな見積もりになる。`backend` パラメータがない、または対応しない capability が指定された場合は、作成できるボリュームがないので 0 を返す |
| `ListVolumes` | 設定済みの全 backend の `Agent.ListVolumes` を `volume_id` 順に並べて返す。`published_node_ids` には許可済みの IQN（= `node_id`）を入れる。`starting_token` は前ページ最後の `volume_id` とし、それより後ろから返す（ページの間にボリュームが増減してもずれない）。`volume_id` として解釈できないトークンは `ABORTED`。いずれかの backend に到達できなければ、一部だけを返さず `UNAVAILABLE`（欠けた一覧で CO がボリュームの消失と判断しないため） |

共通事項:

- `volume_id` ごとのインメモリロックを持ち、同一ボリュームへの並行操作には `ABORTED` を返す。
- Agent のエラーコードは CSI のエラーコードへほぼそのまま対応付ける（Agent の API を CSI のエラーモデルに合わせて設計する）。Agent に到達できない場合は `UNAVAILABLE`。

### 6.4 Node Service

**ホストの `iscsiadm` を `chroot /host` 経由で実行する**（[§3.3](#33-linux-ノード側-open-iscsi-と先行事例) の先行事例と同じ方式）。コンテナ内に open-iscsi を同梱すると、ホストの `iscsid` とのバージョン不整合が起きうるため。

| RPC | 処理 |
|---|---|
| `NodeGetInfo` | `/host/etc/iscsi/initiatorname.iscsi` から IQN を読み `node_id` として返す |
| `NodeStageVolume` | ⓪ `secrets` から CHAP の資格情報を検証（不正なら `INVALID_ARGUMENT`）→ ① ステージ情報を永続化 → ② ノードレコード作成 (`-o new`、`node.startup=manual`、CHAP の設定。[§8.1](#81-chap-認証m4)) → ③ ログイン → ④ `/dev/disk/by-path/ip-<portal>-iscsi-<iqn>-lun-<lun>` の出現待ち（既定 30 秒、超えたら `DEADLINE_EXCEEDED`）→ ⑤ ファイルシステムの場合は未フォーマットなら mkfs し、staging パスへマウント。raw ブロックの場合は④で終わる。②〜④はポータルを先頭から 1 つずつ試し、最初にログインできたものを使う（マルチパスなしで複数ポータルにログインすると、同じ LUN が別々のディスクとして見えるため）。どのポータルでもログインできなければ `UNAVAILABLE` |
| `NodeUnstageVolume` | ① ステージ情報を読む → ② アンマウント → ③ ステージ情報にあるすべてのポータルからログアウト → ④ ノードレコード削除 (`-o delete`) → ⑤ ステージ情報を削除 |
| `NodePublishVolume` | ファイルシステム: staging → target へ bind mount（`readonly` なら `ro`）。ブロック: target にファイルを作り、LUN のデバイスを bind mount。デバイスはステージ情報のポータルから by-path のリンクを探して特定する（ステージ情報の形式は変えない）。ステージされていなければ `FAILED_PRECONDITION` |
| `NodeUnpublishVolume` | アンマウントして target パス（ディレクトリまたはファイル）を削除 |
| `NodeExpandVolume` | ステージ情報からデバイスとログイン中のポータルを特定（ステージ情報がなければ `NOT_FOUND`）→ `iscsiadm -m node -T <iqn> -p <portal> --rescan`（V5）→ `blockdev --getsize64` が `required_bytes` 以上になるまで待つ（既定 30 秒、超えたら `DEADLINE_EXCEEDED`）→ ファイルシステムなら `ResizeFs`（`resize2fs` / `xfs_growfs`）で拡張。`volume_capability` が省略されたら `volume_path` がファイルかどうかで raw ブロックかを判断する |
| `NodeGetVolumeStats` | ファイルシステム: `statfs` でバイト数と inode 数。ブロック（`volume_path` がファイル）: デバイスサイズのみ。`volume_path` が存在しなければ `NOT_FOUND` |

設計上の要点:

- **ステージ情報の永続化**: `NodeUnstageVolume` には接続情報が渡されない（[§3.2](#32-csi-仕様)）ため、`NodeStageVolume` の**最初に** `targetIqn` / `portals` / `lun` を `/var/lib/kubelet/plugins/<ドライバ名>/volumes/<sha256(volume_id)>.json` へ書き出す（一時ファイルに書いてから rename し、途中で落ちても壊れたファイルを残さない）。ログインより前に書くことで、途中で失敗しても後始末ができる。ステージ情報がなく、staging パスにマウントもなければ、`NodeUnstageVolume` は成功を返す。ファイルには `version` を持たせ、後のバージョンでも読めるようにする。
- **冪等性**: `iscsiadm` の終了コード 15（セッションが既に存在）はログイン成功、21（対象なし）はログアウト成功として扱う。`-o new` で既存レコードがあるときも 15 が返る前提で成功扱いにしている（[§16.1](#161-要実機検証事項) V13）。マウント済みなら同じデバイスであることを確認して成功を返し、別のデバイスなら `FAILED_PRECONDITION`。
- **raw ブロック**（M3）: Stage はログインとデバイスの出現待ちだけを行い、Publish でデバイスを Pod 用のファイルへ bind mount する。Unstage は staging パスにマウントがないのでログアウトだけになる。
- **`node.startup=manual`**: ノード再起動後の自動ログインはさせない。再起動後は kubelet が改めて `NodeStageVolume` を呼ぶため、そこで再ログインする。
- フォーマットとマウントは `k8s.io/mount-utils` (`SafeFormatAndMount`, `ResizeFs`) を使う。
- `iscsiadm` の呼び出しは自前の薄いラッパー (`internal/iscsi`) で行う。必要なコマンドは 6 種程度と少なく、csi-lib-iscsi にはタグ付きリリースがないため依存しない。
- Unmap 非対応（[§3.1](#31-windows-server-iscsi-target-server)）のため、`discard` マウントオプションは付けない。

## 7. Agent 設計

### 7.1 API

gRPC で提供する。CSI 自体が gRPC であり Go の依存を増やさずに済むこと、型付きのスキーマとエラーコードが得られることが理由。定義の正本は [api/agent/v1/agent.proto](../api/agent/v1/agent.proto)（`buf lint` の STANDARD ルールに従い、レスポンスは RPC ごとの専用メッセージで包む）。

```proto
syntax = "proto3";
package csiwinsrviscsi.agent.v1;

service AgentService {
  rpc GetInfo(GetInfoRequest) returns (GetInfoResponse);                     // バージョン、プール一覧、ポータル
  rpc CreateVolume(CreateVolumeRequest) returns (CreateVolumeResponse);
  rpc GetVolume(GetVolumeRequest) returns (GetVolumeResponse);
  rpc DeleteVolume(DeleteVolumeRequest) returns (DeleteVolumeResponse);
  rpc AllowInitiator(AllowInitiatorRequest) returns (AllowInitiatorResponse); // exclusive 指定で他 IQN があれば拒否
  rpc DenyInitiator(DenyInitiatorRequest) returns (DenyInitiatorResponse);
  rpc ExpandVolume(ExpandVolumeRequest) returns (ExpandVolumeResponse);       // M3。縮小はしない
  rpc ListVolumes(ListVolumesRequest) returns (ListVolumesResponse);          // M3。作成済みのボリュームだけ
  rpc GetCapacity(GetCapacityRequest) returns (GetCapacityResponse);          // M3。プールの空き容量と容量の上限・下限
}

message Volume {
  string pool = 1;
  string name = 2;                      // volumeName
  string csi_name = 3;                  // Description に記録した CSI の name
  int64 capacity_bytes = 4;
  VhdType vhd_type = 5;
  string target_iqn = 6;
  repeated string portals = 7;          // "host:port"
  uint32 lun = 8;
  repeated string initiator_iqns = 9;   // 許可済みイニシエータ
  bool connected = 10;                  // いずれかのイニシエータがセッションを張っているか
  bool chap_enabled = 11;               // M4。ターゲットが CHAP を要求するか
  bool reverse_chap_enabled = 12;       // M4。ターゲットが相互 CHAP で自身を認証させるか
}

message ChapCredentials {               // M4
  string username = 1;
  string secret = 2;
}

message AllowInitiatorRequest {
  // pool, name, initiator_iqn, exclusive（1〜4）は M1 から
  ChapCredentials chap = 5;             // M4。省略時は CHAP を無効にする
  ChapCredentials reverse_chap = 6;     // M4。相互 CHAP。chap と組で指定する
}
```

`connected` は当初セッション数としていたが、`Get-IscsiServerTarget` の `Status`（Connected / NotConnected）から確実に得られるのは有無だけのため真偽値にした。

エラーコードの規約:

| 状況 | gRPC コード |
|---|---|
| 名前・プール・IQN が不正 | `INVALID_ARGUMENT` |
| 容量が上限 (`limits.maxVolumeSizeBytes`) を超える | `OUT_OF_RANGE` |
| 対象が存在しない、または作成途中 (`Get` / `Allow`) | `NOT_FOUND` |
| 同名で非互換なリソースが存在、または管理対象外のリソースと名前が衝突（`Create`） | `ALREADY_EXISTS` |
| 別のイニシエータが許可済み (exclusive)、セッションが残ったままの削除、管理対象外のリソースへの操作 | `FAILED_PRECONDITION` |
| 同じボリュームへの操作が進行中 | `ABORTED` |
| 呼び出し側のキャンセル・タイムアウト | `CANCELLED` / `DEADLINE_EXCEEDED` |
| その他（cmdlet の失敗など） | `INTERNAL` |

プールの空き容量不足 (`RESOURCE_EXHAUSTED`) は、cmdlet のエラーメッセージを解析しない方針のため M1 では判別せず `INTERNAL` になる。

`DeleteVolume` と `DenyInitiator` は対象が存在しなくても成功を返す。

### 7.2 iSCSI Target Server の操作方法

**Windows PowerShell 5.1 (`powershell.exe`) を子プロセスとして起動し、`IscsiTarget` モジュールの cmdlet を実行する。** 操作は `targetserver.Client` インターフェース（仮想ディスク・ターゲット・マッピング単位のプリミティブ操作）の背後に隠し、次の 2 実装を用意する。ensure 方式の組み立て（[§7.3](#73-各操作の手順)）はプリミティブの上の `volume` パッケージが担うので、両実装で共通になり fake でテストできる。

- `powershell`: 本番用の実装
- `fake`: インメモリ実装。macOS / Linux 上での開発、単体テスト、csi-sanity で使う

実装方針:

- スクリプト本体は `go:embed` で埋め込んだ**固定文字列**（共通の `prelude.ps1` + 操作ごとの `.ps1`）とし、`-EncodedCommand` で渡す。**リクエスト由来の値をスクリプト文字列に連結しない**。パラメータは JSON を Base64 にして標準入力から渡し、スクリプト側でデコードして `ConvertFrom-Json` する（インジェクション対策。Base64 にするのはコンソールのコードページの影響を受けないため）。
- 結果は `{ok, code, message, result}` の JSON を Base64 にし、目印 (`##CSI-WINSRV-ISCSI-RESULT##`) 付きの 1 行で標準出力に返す。モジュールが出す警告などの余計な出力と区別するため。
- **エラーメッセージの文字列解析はしない**。Windows の表示言語によってメッセージが変わるため、「存在しない」「既に存在する」の判定は、スクリプト内で操作の前に一覧を取得して確認し、`NotFound` / `AlreadyExists` などのコードとして返す。
- PowerShell の起動コスト（実測で 1 回あたり約 0.5 秒。[§16.1](#161-要実機検証事項) V7）はプロビジョニング操作としては許容範囲と考える。問題になれば、常駐 PowerShell プロセスの再利用や WMI 直接呼び出しへ、インターフェースを変えずに差し替える。

### 7.3 各操作の手順

すべて「あるべき状態になっているか確認し、なっていなければ作る」という ensure 方式で実装し、どの段階で失敗しても同じリクエストのリトライで収束させる。

**CreateVolume**

1. プール名からディレクトリを解決し、`<poolDir>\<volumeName>.vhdx` を組み立てる（パスがプール配下に収まることを検証）
2. 仮想ディスクを ensure: なければ `New-IscsiVirtualDisk`、`Description` に管理メタデータを設定
3. ターゲットを ensure: なければ `New-IscsiServerTarget`（InitiatorIds なし = 誰も接続不可）、`Description` を設定。`New-IscsiServerTarget` は `Description` を受け取らないため `Set-IscsiServerTarget` を続けて呼び、失敗したら作ったターゲットを消す（説明のないターゲットは管理対象外に見え、以後同名で作成できなくなるため）。ただし 2 つの cmdlet の間でプロセスが強制終了された場合は残りうるので、その際は手動削除が必要
4. マッピングを ensure: `Add-IscsiVirtualDiskTargetMapping -Lun 0`
5. 現在の状態を読み取って `Volume` を返す

**DeleteVolume**（作成の逆順）

1. 管理メタデータを確認（管理対象外なら何もせずエラー）。アクティブなセッションがあれば `FAILED_PRECONDITION`。同名ターゲットが別プールの VHDX をマップしている場合は別ボリュームのものとみなして触らない
2. マッピング削除 → ターゲット削除 → `Remove-IscsiVirtualDisk`
3. **VHDX ファイルを削除**（cmdlet はファイルを消さないため）。パスは `volume_id` から導出できるので、2 と 3 の間で失敗してもリトライで削除できる

**AllowInitiator / DenyInitiator**

`Set-IscsiServerTarget -InitiatorIds` はリスト全体を置き換える（V1）ため、ボリュームロックの中で「現在値を取得 → 追加または除去 → 設定」を行う。

`AllowInitiator` は「現在値を取得 → exclusive の確認 → **CHAP の設定** → InitiatorIds の設定」の順に行う（M4）。CHAP を先にするのは、IQN を許可してから CHAP を有効にするまでの間に、認証なしでログインできる隙間を作らないため。シークレットは読み戻せないので、CHAP を使う要求では IQN が許可済みでも毎回 `Set-IscsiServerTarget -EnableChap -Chap`（相互 CHAP なら `-EnableReverseChap -ReverseChap` も）を実行する。CHAP を使わない要求では、有効になっていれば無効にし、無効なら何もしない。`DenyInitiator` は CHAP の設定を変えない。

**ExpandVolume**

要求を MiB 単位に切り上げ（上限を超えれば `OUT_OF_RANGE`）、現在のサイズが要求以上なら何もせず現在の状態を返す。小さい要求も同じ扱いにし、縮小はしない（CSI の `ControllerExpandVolume` は縮小を求めないため、エラーにするより冪等性を優先した）。そうでなければ `Resize-IscsiVirtualDisk -SizeBytes`。

**ListVolumes**

`Get-IscsiServerTarget` と `Get-IscsiVirtualDisk` を 1 回ずつ取得して突き合わせる。管理メタデータがあり、LUN 0 に設定済みプールの `<volumeName>.vhdx` だけをマップし、その仮想ディスクの所有者が一致するものをボリュームとして返す。作成途中のもの（ターゲットやマッピングがない）は含めない。

**GetCapacity**

プールのディレクトリを含むドライブの空き容量（`DriveInfo.AvailableFreeSpace`）を返す。プールが別ボリュームをマウントしたフォルダの場合は、マウント先ではなくドライブの値になる（V16）。

### 7.4 並行制御と長時間操作

- ボリューム名をキーとする排他ロックを持ち、同一ボリュームへの操作が進行中なら `ABORTED` を即座に返す。
- **cmdlet の実行はリクエストのコンテキストから切り離す**。固定 VHDX の作成はゼロクリアのため長時間かかりうる。呼び出し側がタイムアウトしても Agent は処理を継続し、その間のリトライには `ABORTED` を返し、完了後のリトライには作成済みのボリュームを返す。external-provisioner のリトライ動作とそのまま噛み合う。
- 異なるボリュームへの操作は並行実行する（同時実行数の上限は `limits.maxConcurrentOperations`）。1 操作あたりの上限時間は `limits.operationTimeout`（既定 30 分）。
- 停止時は gRPC の受付を止めたうえで実行中の操作の完了を待ち、待ちきれない場合（30 秒）は取り消す。

### 7.5 Windows サービスとしての実装

- `golang.org/x/sys/windows/svc` で Windows サービスとして動作する。サブコマンド `install` / `uninstall` / `run` を持つ単一バイナリ `csi-winsrv-iscsi-agent.exe`。
- 実行アカウントは `LocalSystem`（iSCSI Target Server の管理に管理者権限が必要なため）。`install` は自動起動と、異常終了時の自動再起動（10 秒間隔）を設定する。
- ログは構造化ログ (`log/slog`) をファイルへ出力し、サービスの開始・停止・致命的エラーは Windows イベントログにも記録する。
- 前提: `Install-WindowsFeature FS-iSCSITarget-Server` が済んでいること。起動時に確認し、未導入なら明確なエラーで終了する。

設定ファイル（`C:\ProgramData\csi-winsrv-iscsi\agent.yaml`）:

```yaml
listen: "0.0.0.0:9443"
tls:
  certFile: 'C:\ProgramData\csi-winsrv-iscsi\tls\server.crt'
  keyFile:  'C:\ProgramData\csi-winsrv-iscsi\tls\server.key'
  clientCAFile: 'C:\ProgramData\csi-winsrv-iscsi\tls\ca.crt'
  allowedClientNames: ["csi-winsrv-iscsi-controller"]   # クライアント証明書の SAN
iscsi:
  portals: ["192.0.2.10:3260"]   # ノードから到達可能なアドレス。省略時は自動検出
pools:
  - name: default
    path: 'D:\iSCSIVirtualDisks\csi'
limits:
  maxVolumeSizeBytes: 1099511627776   # 1 TiB
  maxConcurrentOperations: 4
  operationTimeout: 30m
log:
  file: 'C:\ProgramData\csi-winsrv-iscsi\agent.log'   # サービス実行時は標準エラーが失われるため
  level: info
metrics:                         # M3。省略時はメトリクスを公開しない
  listen: "0.0.0.0:9820"         # 平文 HTTP の /metrics
  refreshInterval: 1m            # ボリューム数と空き容量を Target Server から読み直す間隔
```

全項目と既定値は [deploy/agent/agent.example.yaml](../deploy/agent/agent.example.yaml) を参照。未知のキーはエラーにする（綴り間違いが既定値に化けるのを防ぐため）。プールのディレクトリは Agent 専用とし、起動時に作成する。

## 8. セキュリティ

| 対象 | 対策 |
|---|---|
| Controller ⇔ Agent | **mTLS 必須**。Agent はクライアント証明書を専用 CA で検証し、SAN の許可リストと照合する。平文モードは提供しない |
| Agent の権限範囲 | `LocalSystem` で動くため、API を必要最小限に絞る。操作対象は設定済みプール配下の `.vhdx` と、管理メタデータの付いたリソースのみ。名前は厳格な正規表現で検証 |
| コマンドインジェクション | PowerShell スクリプトは固定、パラメータは JSON でデータとして渡す（[§7.2](#72-iscsi-target-server-の操作方法)） |
| ボリュームへのアクセス制御 | ターゲットごとの InitiatorIds（IQN）。`ControllerPublish` されたノードの IQN のみ許可。M4 からは StorageClass で CHAP（相互 CHAP も可）を選べる（[§8.1](#81-chap-認証m4)） |
| Node Plugin | `privileged` + `hostNetwork` が必須（iSCSI とマウント操作のため）。専用 Namespace に配置し、Pod Security は `privileged` とする |
| 証明書の配布 | Controller 側は Secret としてマウント（cert-manager で発行可能）。Agent 側は手動配置。ローテーション時はファイル再読み込みで対応 |

**v1 の既知のリスク**: IQN は自己申告値であり、ストレージネットワークに到達できる攻撃者は詐称できる。また iSCSI のデータ通信は暗号化されない。v1 では**ストレージ用ネットワークの分離**と Windows ファイアウォールでの接続元制限を導入の前提条件とする。IQN の詐称には M4 の CHAP で対処できるが、CHAP は認証だけでデータは暗号化しないため、ネットワーク分離の前提は変わらない。

### 8.1 CHAP 認証（M4）

**資格情報の受け渡し**: CSI の secrets を使う。StorageClass の `csi.storage.k8s.io/controller-publish-secret-*` と `csi.storage.k8s.io/node-stage-secret-*` に**同じ Secret** を指定すると、external-attacher が `ControllerPublishVolume` に、kubelet が `NodeStageVolume` に、その中身を渡す。Controller はそれを Agent に渡してターゲットに設定し、Node Plugin はノードレコードに設定してからログインする。Secret 名には external-provisioner のテンプレート（`${pvc.namespace}` など）が使えるので、名前空間ごと・PVC ごとにシークレットを分けることもできる。secrets を指定しない StorageClass では、これまでどおり CHAP を使わない。

Secret のキーは Kubernetes の in-tree iSCSI ボリュームや csi-driver-iscsi と同じにする（移行しやすくするため）:

| キー | 意味 |
|---|---|
| `node.session.auth.username` / `node.session.auth.password` | イニシエータがターゲットに対して名乗る CHAP のユーザー名とシークレット。CHAP を使うなら両方必須 |
| `node.session.auth.username_in` / `node.session.auth.password_in` | 相互 CHAP でターゲットがイニシエータに対して名乗るもの。任意だが、指定するなら両方 |

**検証**（Controller・Node Plugin・Agent のそれぞれで、副作用の前に行う。不正なら `INVALID_ARGUMENT`）: 上のキー以外が secrets にあっても無視する（他の用途と Secret を共用できるように）。ユーザー名は 1〜223 文字の印字可能な ASCII（空白を除く）、シークレットは 12〜16 文字の印字可能な ASCII（V9）。相互 CHAP のシークレットは一方向のものと同じであってはならない（RFC 7143 の要求）。

**ターゲット側**: [§7.3](#73-各操作の手順) の `AllowInitiator` を参照。CHAP の状態は `Get-IscsiServerTarget` の `EnableChap` / `EnableReverseChap` から読み、`Volume.chap_enabled` / `reverse_chap_enabled` として返す（V17）。シークレットは `Set-IscsiServerTarget` に `PSCredential` で渡し、PowerShell には固定スクリプト + 標準入力の JSON で渡すので、コマンドラインにもログにも現れない。Agent のリクエストは Controller・Agent のどちらでもログに出さない（protobuf-go は `debug_redact` に対応しておらず、`protosanitizer` も CSI の proto にしか効かないため）。

**ノード側**: ログインの前に `iscsiadm -m node -o update` で `node.session.auth.authmethod`（`CHAP` / `None`）、`username` / `password`、`username_in` / `password_in` を毎回設定する（ensure。CHAP を使わないときは空にする）。ステージ情報にはシークレットを書かない。`NodeUnstageVolume` のログアウトと `NodeExpandVolume` の再スキャンは認証が要らず、ノード再起動後は kubelet が `NodeStageVolume` で secrets を渡し直すため。ノードレコードは `NodeUnstageVolume` で削除される。

**バージョンスキュー**: CHAP を指定した `AllowInitiator` を CHAP を知らない古い Agent が受けると、フィールドを無視して CHAP なしで IQN を許可してしまう。Controller は応答の `chap_enabled` / `reverse_chap_enabled` を要求と突き合わせ、違えば `FAILED_PRECONDITION` を返して、CHAP なしで公開されたことに気付けるようにする（このとき IQN は許可されたままだが、CHAP 導入前と同じ状態であり、ノードは CHAP 付きでログインしようとする）。古い Controller は CHAP を指定しないので、新しい Agent は CHAP を無効のまま扱う。

**シークレットのローテーション**: Secret を書き換えると、次の `ControllerPublishVolume` と `NodeStageVolume` から新しい値が使われる。ログイン済みのセッションは切れないが、接続が切れて open-iscsi が再ログインするときはノードレコードの古い値を使うため、ターゲット側だけが新しい値になっていると再接続に失敗する。ローテーションは Pod を止めてボリュームをデタッチしてから行う。

**既知のリスク**: `iscsiadm` はシークレットをコマンドライン引数で受け取る（標準入力などから読む方法がない）ため、実行中の短い間、ホストの `/proc/<pid>/cmdline` から読める。ノードのホストに入れる利用者はそもそもノードレコード（`/etc/iscsi/nodes`）も読めるため、これは受け入れる。

## 9. 障害時の挙動

| 障害 | 影響と回復 |
|---|---|
| Agent 停止 | 作成・削除・アタッチ・拡張が `UNAVAILABLE` で失敗し、サイドカーがリトライする。**マウント済みボリュームの I/O には影響しない** |
| Controller 停止 | 同上。Deployment により再起動される |
| Windows Server 再起動 | iSCSI セッションが切断される。open-iscsi が再接続を試み、`replacement_timeout`（既定 120 秒）を超えると I/O エラーとなりファイルシステムが読み取り専用になりうる。ターゲット構成は永続化されているため、復帰後は再接続できる。計画停止時は事前に Pod を退避する運用とする |
| Node Plugin 再起動 | iSCSI セッションとマウントはホスト側に残るため影響なし |
| ノード障害 | VolumeAttachment が削除されると `ControllerUnpublish` により ACL から IQN が外れる。既存セッションが即座に切断されるかは要検証（[§16.1](#161-要実機検証事項) V2）。切断されない場合はターゲットの無効化→有効化でセッションを強制切断する |
| 作成・削除の途中失敗 | ensure 方式のためリトライで収束する。PVC が先に消えた等でリトライされない孤児リソースは、`csi-winsrv-iscsi orphans` で検出する（M3）。`kubectl get pv -o json` の出力と各 Agent の `ListVolumes` を突き合わせ、PV から参照されないボリュームと、ボリュームが見つからない PV を表示する。Kubernetes API は呼ばず（Controller を CO 非依存に保つため）、削除もしない（判断は管理者に委ねる）。作成途中で止まったリソースは `ListVolumes` に現れないため対象外 |

## 10. デプロイ

**Kubernetes 側**

- `CSIDriver` オブジェクト: `attachRequired: true`、`podInfoOnMount: false`、`fsGroupPolicy: File`、`volumeLifecycleModes: [Persistent]`
- Controller: Deployment（レプリカ 2 + リーダー選出）。サイドカーは external-provisioner / external-attacher / external-resizer / livenessprobe。バックエンド設定は Secret からマウント。external-attacher には CHAP の Secret を読むため `secrets` の `get` を許可する（M4。upstream の定義にある `list` は名前を指定した取得には要らないので付けない）
- Node Plugin: DaemonSet。サイドカーは node-driver-registrar / livenessprobe。`hostNetwork: true`、`privileged: true`。ホストの `/` を `/host` に、`/var/lib/kubelet` を `Bidirectional` で、`/dev` をマウント
- サイドカーのバージョンは実装時点の最新安定版に固定する
- マニフェストは kustomize ベースで `deploy/` に置く（Helm chart 化は要望次第）

Controller のバックエンド設定（全項目は [deploy/kubernetes/controller-config.example.yaml](../deploy/kubernetes/controller-config.example.yaml)）:

```yaml
backends:
  - name: winsrv01
    endpoint: winsrv01.example.internal:9443
    serverName: winsrv01.example.internal  # 任意。Agent の証明書の名前。既定は endpoint のホスト部
    tls:
      caFile: /etc/csi-winsrv-iscsi/tls/ca.crt
      certFile: /etc/csi-winsrv-iscsi/tls/tls.crt
      keyFile: /etc/csi-winsrv-iscsi/tls/tls.key
    portals: []   # 指定すると Agent の報告値を上書き（IP アドレスのみ）
```

M2 で実装したマニフェストは [deploy/kubernetes](../deploy/kubernetes)（`kubectl apply -k deploy/kubernetes`）。Controller と Node Plugin はイメージが異なる（[§11](#11-リポジトリ構成)）。設定ファイルと証明書は、それぞれ Secret `csi-winsrv-iscsi-controller-config`（キー `controller.yaml`）と `csi-winsrv-iscsi-controller-tls`（キー `ca.crt` / `tls.crt` / `tls.key`、cert-manager の Certificate で作れる形）として別途作成する。証明書の Secret は `subPath` を使わずディレクトリとしてマウントし、ローテーション後のファイルを再起動なしで読めるようにする。Controller はクライアント証明書をハンドシェイクごとに読み直すが、CA は起動時に 1 回だけ読む（CA の入れ替えは計画作業として再起動を伴ってよいため）。

| サイドカー | バージョン（M2 時点の最新安定版） |
|---|---|
| external-provisioner | v6.4.1 |
| external-attacher | v4.13.1 |
| node-driver-registrar | v2.18.1 |
| livenessprobe | v2.20.1 |
| external-resizer | v2.3.1（M3 で追加） |

Node Plugin は `hostNetwork` で動くため、ヘルスチェックのポートは他の CSI ドライバと衝突しにくい 9818（livenessprobe）と 9819（node-driver-registrar）にする。メトリクスは Controller が 9810、Node Plugin が 9817（`--metrics-address`）。

external-provisioner のストレージ容量追跡（`--enable-capacity`）は有効にしていない。`GetCapacity` は実装済みだが、追跡には CSIStorageCapacity などの RBAC が追加で要り、`volumeBindingMode: Immediate` では使われないため。

**ノードの前提条件**: open-iscsi がインストールされ `iscsid` が起動していること、IQN が一意であること。

**Windows Server 側**: iSCSI Target Server 役割の追加 → Agent バイナリと設定・証明書の配置 → `csi-winsrv-iscsi-agent.exe install` → ファイアウォールで Agent ポート（Controller からのみ）と 3260/tcp（ノードからのみ）を許可。手順の詳細は [setup-windows_ja.md](setup-windows_ja.md)。Kubernetes 側の手順は [setup-kubernetes_ja.md](setup-kubernetes_ja.md)。

## 11. リポジトリ構成

```
cmd/
  csi-winsrv-iscsi/          # Linux 用。サブコマンド controller / node（同一イメージ）
  csi-winsrv-iscsi-agent/    # Windows 用。サブコマンド run / install / uninstall
api/
  agent/v1/agent.proto       # Agent の gRPC 定義と生成コード
internal/
  driver/                    # CSI Identity / Controller / Node の実装と csi-sanity テスト
  csiapp/                    # Controller / Node Plugin の配線とコマンドライン
  agentclient/               # Controller から Agent を呼ぶクライアント（backend 設定、mTLS）と、その fake
  mounter/                   # k8s.io/mount-utils のラッパーと、その fake
  stage/                     # ステージ情報の永続化
  iqn/                       # iSCSI 名の検証（Controller と Agent で共用）
  chap/                      # CHAP の資格情報の読み取りと検証（Controller・Node Plugin・Agent で共用。M4）
  keylock/                   # ボリューム単位の TryLock（Controller、Node、Agent で共用）
  requestid/                 # リクエスト ID の受け渡し
  metrics/                   # Prometheus のレジストリ、gRPC メトリクス、/metrics の HTTP サーバー（共用）
  orphans/                   # 孤児ボリュームの検出（orphans サブコマンド）
  agent/
    server/                  # gRPC サーバー、ロック、長時間操作の管理
    targetserver/            # Client インターフェース（プリミティブ操作）
      powershell/            #   本番実装（.ps1 を go:embed）
      fake/                  #   インメモリ実装
    volume/                  # ensure 方式のボリューム操作（プリミティブの組み立て）
    config/                  # 設定ファイルの読み込みと検証
    agentmetrics/            # Agent 固有のメトリクス（PowerShell の所要時間、ボリューム数、空き容量）
    app/                     # 配線とコマンドライン
    winsvc/                  # Windows サービス連携（build tag: windows）
  iscsi/                     # iscsiadm ラッパーと、その fake
  mtls/                      # 証明書を再読み込みする mTLS 設定
  volumeid/                  # volume_id / volumeName の生成と解析
deploy/                      # kustomize マニフェスト
test/e2e/                    # 外部ストレージ E2E スイート用の testdriver 定義
build/                       # GoReleaser が使う Dockerfile（Controller 用と Node Plugin 用）
.goreleaser.yaml             # 配布物のビルド設定
README.md                    # 概要と導入の入口（英語。日本語版は README_ja.md）
docs/
  design.md                  # 本ドキュメント
  setup-windows.md           # Windows Server 側（Agent）の導入手順（英語。日本語版は setup-windows_ja.md）
  setup-kubernetes.md        # Kubernetes 側（Controller、Node Plugin）の導入手順（英語。日本語版は setup-kubernetes_ja.md）
.golangci.yml                # golden config ベースの lint / フォーマット設定
Makefile                     # generate / fmt / lint / test / build
```

- Go モジュールパスは `github.com/bear-san/csi-winsrv-iscsi`。
- Agent の Windows 依存コードは `winsvc` と `targetserver/powershell` に閉じ込め、それ以外は macOS / Linux でもビルド・テストできるようにする。
- 配布物は **GoReleaser**（[.goreleaser.yaml](../.goreleaser.yaml)）でビルドする。tag `v*` の push で GitHub Actions がリリースし、ローカルでは `make snapshot` で公開せずに同じ物を作れる。
  - Linux 用バイナリ（amd64 / arm64）と、そこから作る 2 つのコンテナイメージ（マルチアーキテクチャ）:
    - `ghcr.io/bear-san/csi-winsrv-iscsi`（Controller 用）: **distroless/static**（nonroot）。外部コマンドを使わないため。
    - `ghcr.io/bear-san/csi-winsrv-iscsi-node`（Node Plugin 用）: **Debian slim**。`k8s.io/mount-utils` が `mount` / `blkid` / `mkfs.ext4` / `mkfs.xfs` / `fsck` をイメージ内から実行するため distroless にできない（2026-12-03 決定）。`iscsiadm` は従来どおりホストのものを `chroot /host` で使う。
  - Agent の Windows 用バイナリ（amd64）を、設定例と一緒に zip で配布する。
  - ベースイメージはタグとダイジェストで固定する。バージョンは Go が git のタグから埋め込むモジュール情報を使う。

### 11.1 実装規約

すべての実装に適用する（2026-12-02 決定）。Go / CSI / Kubernetes コンポーネントの実装上のベストプラクティスを含む詳細は、リポジトリ直下の [CLAUDE.md](../CLAUDE.md) にまとめている。

| 規約 | 内容 |
|---|---|
| lint / フォーマット | [golden config for golangci-lint](https://github.com/maratori/golangci-lint-config) をベースにした `.golangci.yml` を置き、`golangci-lint` で強制する。CI で違反をエラーとし、`//nolint` は理由の記載を必須とする |
| テスト | 関数ごとにユニットテストを書く。外部との境界（Agent の gRPC クライアント、iSCSI Target Server の操作、`iscsiadm`、マウンタ）はインターフェースで切り、fake 実装を使ってテストする |
| コメント | **WHY（なぜそうするのか）だけを書き、WHAT（何をしているか）は書かない**。godoc などの 1 行コメントは例外 |

## 12. テスト戦略

| レベル | 内容 | 実行環境 |
|---|---|---|
| 単体テスト | 関数ごとに用意する。Agent の fake クライアント、`targetserver/fake`、`iscsiadm` とマウンタのフェイクを使い、冪等性・エラー対応・並行制御を検証 | どこでも |
| CSI 適合性 | [csi-test](https://github.com/kubernetes-csi/csi-test) の `csi-sanity` を、フェイクのバックエンドで動かしたドライバに対して実行 | Linux (CI) |
| Agent 結合テスト | 実際の iSCSI Target Server に対して `powershell` 実装を検証（build tag `integration`） | Windows Server VM |
| E2E | Kubernetes の外部ストレージ E2E スイート (`-storage.testdriver`) を実クラスタで実行 | Linux ノードの VM + Windows Server VM |

iSCSI はホストのカーネルと `iscsid` に依存するため、kind などコンテナ内クラスタでの E2E は対象外とする。

## 13. 可観測性

- ログ: 全コンポーネントで `log/slog` による構造化ログ。CSI リクエストごとに `volume_id` と操作名を付与し、Controller → Agent 間は gRPC メタデータでリクエスト ID を引き回す。
- メトリクス（M3）: Prometheus 形式。グローバルなレジストリは使わず、起動時に作ったものを注入する。
  - Controller / Node（`--metrics-address`）と Agent（`metrics.listen`）: `csi_winsrv_iscsi_<controller|node|agent>_grpc_requests_total{method,code}` と `..._grpc_request_duration_seconds{method}`、Go ランタイムとプロセスのメトリクス。
  - Agent のみ: `csi_winsrv_iscsi_agent_powershell_operation_duration_seconds{operation,result}`（`result` は `ok`、スクリプトの失敗コード、`error`）、`..._agent_volumes{pool}`、`..._agent_pool_available_bytes{pool}`、`..._agent_inventory_refresh_errors_total`、`..._agent_inventory_last_refresh_timestamp_seconds`。ボリューム数と空き容量は scrape のたびに PowerShell を起動しないよう、`metrics.refreshInterval` ごとに読み直す。
  - Agent の `/metrics` は平文 HTTP で認証もないため、ファイアウォールで Prometheus からの接続だけを許可する。
- ヘルスチェック: CSI `Probe` は常に Ready を返す軽い処理にする。サイドカーが頻繁に呼ぶため、Agent への到達性はそれぞれの操作の `UNAVAILABLE` で表す。

## 14. マイルストーン

| | 内容 | 完了条件 |
|---|---|---|
| **M0** | 実機検証（[§16.1](#161-要実機検証事項)）と未決事項の確定 | 設計の前提が確認され、本ドキュメントが更新されている |
| **M1** | Agent: proto 定義、`fake` / `powershell` バックエンド、Create / Delete / Get / Allow / Deny、mTLS、Windows サービス化 | Windows Server 上で結合テストが通る（実装済み。2026-12-03 に実機で結合テスト通過） |
| **M2** | Controller と Node Plugin の基本機能、マニフェスト | PVC 作成 → Pod からマウント → 削除が通り、csi-sanity が通る（実装済み。csi-sanity はフェイクの iSCSI とマウンタ、実際の Agent 実装 + フェイクの Target Server で通過。2026-12-04 に実クラスタで動作確認済み） |
| **M3** | ボリューム拡張、raw ブロック、`GetCapacity`、メトリクス、孤児検出 | 外部ストレージ E2E の該当スイートが通る（実装済み。csi-sanity は通過。2026-12-05 に [test/e2e/testdriver.yaml](../test/e2e/testdriver.yaml) で実クラスタの E2E 74 件が通過） |
| **M4** | CHAP（最初に着手。2026-12-05 決定）、スナップショット／クローン、マルチパス | CHAP: CHAP と相互 CHAP を指定した StorageClass で外部ストレージ E2E が通る |

## 15. 検討した代替案

| 論点 | 採用 | 不採用とした案と理由 |
|---|---|---|
| ターゲットの粒度 | 1 ボリューム = 1 ターゲット | **1 ノード = 1 ターゲット**（ボリュームを LUN として追加）: ボリューム数上限が 512 に伸びるが、LUN の動的な追加・削除に伴う再スキャンと stale デバイスの処理が必要になり、セッションを共有するためデタッチ時の安全確認も複雑になる。アクセス制御もノード単位に粗くなる |
| Windows の操作経路 | 常駐 Agent | **WinRM / SSH で Controller から直接 PowerShell を実行**: 要件（Agent を置く）に反するうえ、Kubernetes 側に Windows の管理者資格情報を置くことになり、権限範囲を絞れない |
| Agent の実装方式 | PowerShell cmdlet 呼び出し | **WMI (`WT_*` クラス) を Go から直接呼ぶ**: 高速だが、クラスの公式ドキュメントが乏しく実装・保守コストが高い。インターフェースで隔離し、必要になれば差し替える |
| Agent の API | gRPC | **REST**: 技術的な問題はないが、CSI と同じ gRPC に揃えたほうが依存とエラーモデルを統一できる |
| node_id | イニシエータ IQN | **ノード名**: Controller が IQN を得るために Kubernetes API を参照する必要が生じる。**専用 iface に決定的な IQN を設定**: ホストの既定 IQN に依存しなくなり IQN 重複問題も避けられるが、ノード側の構成が増える。IQN 重複が実運用で問題になれば再検討する |
| ノードでの iSCSI 操作 | ホストの `iscsiadm` を chroot で実行 | **コンテナ内で iscsid を動かす**: ホストの iscsid と競合しうる。**csi-lib-iscsi を使う**: タグ付きリリースがなく、必要な機能も少ない |
| アクセス制御のタイミング | `ControllerPublish` で IQN を許可 | **アタッチ処理を省略し全ノードを常時許可 (`IQN:*`)**: external-attacher が不要になるが、どのノードからも全ボリュームに接続でき、フェンシングができない |

## 16. 要検証事項と未決事項

### 16.1 要実機検証事項

公式ドキュメントに記載がなく、M0 で実機確認する。結果によっては設計を修正する。

| # | 項目 | 設計への影響 |
|---|---|---|
| V1 | `Set-IscsiServerTarget -InitiatorIds` はリスト全体の置き換えか | `AllowInitiator` / `DenyInitiator` の実装 |
| V2 | InitiatorIds から外したとき、またはターゲットを削除したとき、既存セッションは切断されるか | ノード障害時のフェンシング、`DeleteVolume` の事前チェック |
| V3 | `TargetName` の文字種・長さの制約と、自動採番される IQN の形式 | volumeName の規則（`pvc-<uuid>` の 40 文字が使えるか） |
| V4 | スケーラビリティ上限は Windows Server 2019 / 2022 / 2025 でも同じか | サーバーあたりのボリューム数の目安 |
| V5 | オンライン拡張後、Linux 側で再スキャンのみで新サイズを認識できるか | `NodeExpandVolume` の手順 |
| V6 | `Description` の最大長 | 管理メタデータの形式 |
| V7 | PowerShell の起動を含む各操作の所要時間 | 常駐プロセス化や WMI 化の要否 |
| V8 | 固定 VHDX の作成時間（サイズ別）と `Stop-IscsiVirtualDiskOperation` による中断 | 長時間操作の扱い、`vhdType: fixed` を提供するか |
| V9 | CHAP シークレットの長さ制約 | M4 の設計 |
| V10 | CI（GitHub Actions の Windows ランナー等）で iSCSI Target Server 役割を追加できるか | Agent 結合テストの自動化方法 |
| V11 | cmdlet が返すオブジェクトのプロパティ名と型（`DiskType`、`Status`、`InitiatorIds` の `Method` / `Value`、`LunMappings`、`Portals` の `IPEndpoint` など） | `prelude.ps1` / `get-portals.ps1` の変換処理 |
| V12 | `-EncodedCommand` 実行時に標準入力からパラメータを読めるか（`[Console]::In.ReadToEnd()`） | PowerShell バックエンドのパラメータ受け渡し |
| V13 | 既存のノードレコードに `iscsiadm -o new` を実行したときの終了コード（15 を想定） | `internal/iscsi` の冪等性 |
| V14 | IPv6 ポータルでログインしたときの `/dev/disk/by-path` のリンク名（`ip-[addr]:port-…` を想定） | Node Plugin のデバイス特定 |
| V15 | セッションのある仮想ディスクを `Resize-IscsiVirtualDisk` で拡張できるか（動的・固定それぞれ） | `VolumeExpansion.ONLINE` の広告。できなければ `OFFLINE` に変える |
| V16 | `DriveInfo.AvailableFreeSpace` がプールのあるボリュームの空き容量を表すか（マウントポイントのフォルダの場合を含む） | `GetCapacity` とメトリクスの値 |
| V17 | `Set-IscsiServerTarget` の `-EnableChap` / `-Chap` / `-EnableReverseChap` / `-ReverseChap` の挙動（`-EnableChap $false` を資格情報なしで指定できるか、`Get-IscsiServerTarget` の `EnableChap` / `EnableReverseChap` で状態を読めるか）と、Linux の open-iscsi から CHAP・相互 CHAP でログインできるか | M4 の CHAP の実装 |

実機での確認結果（2026-12-03、1 台で結合テストを実行）:

- V1: 置き換えである（2 回目の設定で 1 回目の IQN が残らない）。
- V11: `InitiatorIds` の `Method` は列挙型名の `Iqn` で返る。Agent は大文字小文字を区別せずに比較する。
- V12: 読める。

実機での確認結果（2026-12-05、E2E テスト中の Agent ログと `Measure-Command`）:

- V7: PowerShell の起動は約 0.5 秒。一方、IscsiTarget の cmdlet は `-ComputerName` を省略すると処理内容によらず 1 回あたり約 4.6〜4.8 秒かかり、CreateVolume が Agent 内だけで約 54 秒になってサイドカーの `--timeout=60s` を超えた。`-ComputerName localhost` を付けると 0.07〜0.1 秒になる。このため `prelude.ps1` で `$PSDefaultParameterValues` を使い、すべての IscsiTarget cmdlet に `-ComputerName localhost` を付ける。この対処で足りるため、常駐プロセス化や WMI 化は現時点では行わない。
- V5: 認識できる。オンライン拡張の E2E が通った。Pod 稼働中のファイルシステム拡張は 70〜80 秒かかるが、kubelet の定期処理を待つためでドライバの処理時間ではない。
- V15: 動的 VHDX はセッションのある状態で拡張できる（オンライン拡張の E2E が通過）。固定 VHDX は未確認。
- VHDX は iSCSI Target サービスが SYSTEM 所有で作るため、昇格していないシェルでは作成はできても `Remove-Item` が拒否される。LocalSystem で動く Agent では問題にならない。結合テストは昇格していなければ最初に失敗させる。

V1、V11、V12（M3 からは拡張・一覧・空き容量の取得も）は `internal/agent/targetserver/powershell/integration_test.go`（`-tags integration`、Windows 上で `CSI_WINSRV_ISCSI_TEST_DIR` を指定して実行）で確認できる。

### 16.2 未決事項

実装着手前に決めたいこと。

| # | 項目 | 現状の仮置き |
|---|---|---|
| Q1 | ~~CSI ドライバ名、コンテナイメージのレジストリ~~ | **決定済み (2026-12-03)**: ドライバ名 `winsrv-iscsi.csi.in-forest.cloud`、イメージ `ghcr.io/bear-san/csi-winsrv-iscsi`（Controller）と `ghcr.io/bear-san/csi-winsrv-iscsi-node`（Node Plugin）。Go モジュールパスは `github.com/bear-san/csi-winsrv-iscsi`（2026-12-02 決定） |
| Q2 | サポートする Windows Server のバージョン | 2019 / 2022 / 2025 |
| Q3 | サポートするノード OS・ディストリビューション | Linux のみ（open-iscsi が動くもの） |
| Q4 | ~~想定規模。サーバー 1 台あたり約 256 ボリュームという上限は許容できるか~~ | **決定済み (2026-12-02)**: 許容できる。「1 ボリューム = 1 ターゲット」で確定 |
| Q5 | ~~CHAP は v1 に必要か~~ | **決定済み (2026-12-05)**: v1 には入れず、M4 の最初に対応する（[§8.1](#81-chap-認証m4)） |
| Q6 | スナップショット／クローンの優先度 | M4 |
| Q7 | 配布形式（kustomize のみか、Helm chart も必要か） | kustomize |

## 17. 参考資料

- [iSCSI Target Server scalability limits](https://learn.microsoft.com/en-us/windows-server/storage/iscsi/iscsi-target-server-limits)
- [IscsiTarget PowerShell モジュール](https://learn.microsoft.com/en-us/powershell/module/iscsitarget/)
- [Container Storage Interface 仕様](https://github.com/container-storage-interface/spec/blob/master/spec.md)
- [Kubernetes CSI Developer Documentation](https://kubernetes-csi.github.io/docs/)
- [kubernetes-csi/csi-driver-iscsi](https://github.com/kubernetes-csi/csi-driver-iscsi)
- [kubernetes-csi/csi-lib-iscsi](https://github.com/kubernetes-csi/csi-lib-iscsi)
- [kubernetes-csi/csi-test](https://github.com/kubernetes-csi/csi-test)
