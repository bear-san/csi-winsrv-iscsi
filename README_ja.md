# csi-winsrv-iscsi

[English](README.md) | 日本語

**Windows Server の iSCSI Target Server** を Kubernetes のストレージとして使う CSI ドライバ。PersistentVolume がプロビジョニングされると、Windows Server 上に VHDX と専用の iSCSI ターゲットを作る。Pod が動くノードはそのターゲットにログインし、ボリュームをマウントする。

> **ステータス: 開発中、未リリース。** Agent（マイルストーン M1）は実機の Windows Server で結合テストを通過している。Controller と Node Plugin（M2）は [csi-sanity](https://github.com/kubernetes-csi/csi-test) を通過し、実クラスタでも動作を確認済み（PVC の作成、Pod からのマウント、削除）。M3（拡張、raw ブロック、容量、メトリクス、孤児検出）は実装済みで csi-sanity を通過している。外部ストレージ E2E スイートの実クラスタでの実行はまだ。

## アーキテクチャ

```mermaid
flowchart LR
  subgraph k8s["Kubernetes クラスタ"]
    controller["Controller<br/>(Deployment)"]
    node["Node Plugin<br/>(DaemonSet)"]
  end
  subgraph win["Windows Server"]
    agent["Agent<br/>(Windows サービス)"]
    target["iSCSI Target Server"]
  end
  controller -- "gRPC + mTLS" --> agent
  agent -- "PowerShell" --> target
  node -- "iSCSI" --> target
```

| コンポーネント | 稼働場所 | 役割 |
|---|---|---|
| Controller | Kubernetes（Deployment） | CSI の Controller サービス。Agent にボリュームの作成・削除と、ノードのイニシエータの許可を依頼する |
| Node Plugin | 各 Linux ノード（DaemonSet） | CSI の Node サービス。ホストの open-iscsi でログインし、フォーマットとマウントを行う |
| Agent | Windows Server（Windows サービス） | PowerShell の `IscsiTarget` モジュールで iSCSI Target Server を操作する gRPC サーバー |

- **データの経路**: データは Controller も Agent も通らない。どちらかが止まっても、マウント済みのボリュームは使い続けられる。
- **1 ボリューム = 1 ターゲット**: 各ボリュームは VHDX 1 個を専用ターゲットの LUN 0 として公開するので、アクセス制御はボリューム単位になる。Windows Server 1 台あたり約 256 ボリュームを想定しており、それ以上はサーバー（backend）を増やして対応する。
- **既存環境との共存**: Agent は自分が作ったリソースだけを操作するので、同じ Windows Server でほかの iSCSI ターゲットも提供できる。

## 機能

- ボリュームの動的プロビジョニングと削除（VHDX は容量可変 / 固定）
- アタッチとデタッチ、イニシエータ IQN によるノード単位のアクセス制御
- ext4 と xfs のファイルシステム、および raw ブロックボリューム。`ReadWriteOnce`
- オンラインでのボリューム拡張
- 容量の報告（`GetCapacity`）、ボリュームの一覧、kubelet 向けのボリューム統計
- Controller、Node Plugin、Agent からの Prometheus メトリクス
- PersistentVolume から参照されないボリュームを報告する `csi-winsrv-iscsi orphans`
- 複数の Windows Server（backend）と、サーバーごとの複数の VHDX 配置ディレクトリ（pool）
- 冪等な操作。途中で失敗しても、リトライで正しい状態に収束する
- Controller と Agent の間の mTLS。証明書は再起動なしでローテーションできる
- iSCSI のログインの CHAP・相互 CHAP（任意。StorageClass ごとに設定）

今後の予定（[マイルストーン](docs/design.md#14-マイルストーン)）:

- **M4**: スナップショットとクローン、マルチパス

## 動作要件

- **Windows Server**: iSCSI Target Server の役割を入れた Windows Server（2019 / 2022 / 2025 を想定）。
- **Kubernetes**: Linux ノードに open-iscsi が入って `iscsid` が動いており、イニシエータ名がノードごとに一意であること。
- **ネットワーク**: ノードから Windows Server の 3260/tcp に、Controller から Agent（既定 9443/tcp）に届くこと。iSCSI の通信は CHAP を使っても暗号化されないので、ストレージ用に分離したネットワークで使う。

## 導入

1. [Windows Server に Agent を導入する](docs/setup-windows_ja.md)
2. [Kubernetes に Controller と Node Plugin を導入する](docs/setup-kubernetes_ja.md)

CSI ドライバ名は `winsrv-iscsi.csi.in-forest.cloud`。配布物は次のとおり。

| 配布物 | 内容 |
|---|---|
| `ghcr.io/bear-san/csi-winsrv-iscsi` | Controller のイメージ（distroless、amd64 / arm64） |
| `ghcr.io/bear-san/csi-winsrv-iscsi-node` | Node Plugin のイメージ（Debian slim、amd64 / arm64） |
| `csi-winsrv-iscsi-agent_<version>_windows_amd64.zip` | Windows Server 用の Agent。[GitHub Releases](https://github.com/bear-san/csi-winsrv-iscsi/releases) で配布する |

## 開発

設計とその理由は [Design Doc](docs/design.md)、実装ルールは [CLAUDE.md](CLAUDE.md) にまとめている。

| コマンド | 内容 |
|---|---|
| `make fmt lint test build` | フォーマット、lint（Linux と Windows）、テスト、ビルド。変更を完了とする前に必ず通す |
| `make generate` | `api/agent/v1/agent.proto` を lint し、Agent の gRPC コードを生成し直す |
| `make snapshot` | GoReleaser でリリース用のバイナリ、アーカイブ、イメージを、公開せずに手元でビルドする |
| `make release-check` | `.goreleaser.yaml` を検証する |
| `make manifests` | Kubernetes のマニフェストを出力する |

- **ツールのバージョン固定**: golangci-lint と GoReleaser は、`Makefile` で固定したバージョンを `bin/` に入れて使う。
- **csi-sanity**: `go test` の中で実行される（`internal/driver/sanity_test.go`）。
- **外部ストレージ E2E**: [test/e2e/testdriver.yaml](test/e2e/testdriver.yaml) が Kubernetes の E2E スイート向けのドライバ定義。先に StorageClass `winsrv-iscsi` を作ってから、クラスタに対して `e2e.test -ginkgo.focus='External.Storage' -storage.testdriver=test/e2e/testdriver.yaml` を実行する。
- **Agent の結合テスト**: iSCSI Target Server の役割を入れた Windows Server が必要。管理者として起動したシェルで実行する。

  ```powershell
  $env:CSI_WINSRV_ISCSI_TEST_DIR = 'D:\csi-test'
  go test -tags integration -run TestIntegration ./internal/agent/targetserver/powershell/
  ```

`v*` に一致するタグを push すると、リリースが公開される。
