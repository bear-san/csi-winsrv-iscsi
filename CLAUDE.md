# csi-winsrv-iscsi

Windows Server の iSCSI Target Server をバックエンドとする CSI ドライバ。Controller / Node Plugin（Linux、Kubernetes 上）と Agent（Windows サービス）の 3 コンポーネントを Go で実装する。

- 設計の正本は [docs/design.md](docs/design.md)。実装前に該当箇所を読み、設計を変える変更では同じ変更の中で Design Doc も更新する。
- README とセットアップガイド（`docs/setup-*.md`）は英語で書き、日本語訳を `*_ja.md` に置く。どちらかを変えたら、同じ変更でもう一方も更新する。Design Doc と CLAUDE.md は日本語のみ。
- Design Doc §16.1 の「要実機検証事項」は未確認の前提。挙動を決め打ちせず、依存するコードには該当する番号（V1 など）を理由としてコメントに残す。

## 必須ルール

1. **モジュールパス**は `github.com/bear-san/csi-winsrv-iscsi`。
2. **lint とフォーマット**は [golden config](https://github.com/maratori/golangci-lint-config) ベースの `.golangci.yml` と golangci-lint (v2) で強制される。設定を緩めて通すのではなく、コードを直す。
3. **テスト**は関数ごとのユニットテストと、fake client を使ったテストを、実装と同じ変更で書く。
4. **コメントは WHY のみ**を書く。コードを読めば分かる WHAT は書かない。godoc などの 1 行コメントは例外。

## 完了の条件

コードを変更したら、以下がすべて通ってから完了とする。

```bash
make fmt lint test build
```

- golangci-lint は golden config が対象とするバージョン（`Makefile` の `GOLANGCI_LINT_VERSION`）を `bin/` に入れて使う。PATH 上の golangci-lint はバージョンが違うと設定を読めないので使わない。
- `lint` と `build` は Linux と Windows (`GOOS=windows`) の両方で行う。Windows 専用ファイル（`_windows.go`、`integration` タグ）は片方だけでは検査されないため。
- `.proto` を変更したら `make generate`（`buf lint` と `buf generate`）を実行し、生成コードもコミットする。
- 配布物（バイナリ、イメージ）は GoReleaser でビルドする。`.goreleaser.yaml` や `build/` の Dockerfile を変更したら `make release-check` と `make snapshot` で確認する。

## golden config で特に効く制約

設定の全体は `.golangci.yml` を参照。書く前に知っておくべきもの:

- **テストは外部パッケージ** (`package foo_test`) に書く (`testpackage`)。非公開関数のテストは `internal_test.go`、テスト用の公開は `export_test.go` に置く。
- **グローバル変数と `init()` は禁止** (`gochecknoglobals`, `gochecknoinits`)。依存はコンストラクタで注入する。sentinel error と `//go:embed` は許可される。
- **`log` パッケージは `main.go` 以外で禁止**。`log/slog` を使い、グローバルロガーは使わず、`ctx` があるスコープでは `InfoContext` などを使う (`depguard`, `sloglint`)。
- **`err` などの再宣言によるシャドーイングは禁止** (`govet` の `shadow` を strict で有効化)。`err` を宣言済みのスコープで `if err := f(); err != nil` と書けないので、`err = f()` で代入してから判定する。
- `//nolint` は対象 linter の明示と理由の記載が必須 (`nolintlint`)。使われていない `//nolint` もエラーになる。
- 型名が独自 string 型の enum は `switch` / map リテラルで全値の網羅を求められる (`exhaustive`)。空 map は `make` で作る。
- 名前付き戻り値は禁止 (`nonamedreturns`)。`return nil, nil` は禁止 (`nilnil`)。
- 型アサーションは必ず ok を確認する (`errcheck`)。enum の `switch` は全ケースを網羅する (`exhaustive`)。
- proto メッセージのフィールドは getter (`req.GetVolumeId()`) で読む (`protogetter`)。
- 外部コマンドや HTTP は必ず `context` 付きの API を使う (`noctx`)。
- 関数は 100 行 / 50 文、認知的複雑度 20、行長 120 まで (`funlen`, `gocognit`, `golines`)。
- マジックナンバーは名前付き定数にする (`mnd`)。`fmt.Print*` は使わない (`forbidigo`)。
- テストでは `t.TempDir()` / `t.Context()` / `t.Setenv()` を使う (`usetesting`)。

## Go

- **context**: 第 1 引数で受けて下流へ渡す。構造体に保持しない。例外は Agent の長時間操作（Design Doc §7.4）で、リクエストから切り離す箇所は `context.WithoutCancel` を使い理由をコメントする。
- **エラー**: `%w` でラップし、判定は `errors.Is` / `errors.As` で行う。エラーメッセージの文字列比較はしない。ログに出して返す、の二重報告をしない。
- **gRPC ステータスへの変換は RPC ハンドラ層の 1 か所**で行う。`internal/` の各パッケージはドメインのエラー（sentinel または型）を返す。
- **インターフェースは使う側のパッケージで小さく定義**し、実装は具体型を返す。
- **fake は状態を持つ手書きの実装**にする（呼び出し順を期待値として検証するモックにはしない）。エラー注入のフックを持たせ、失敗経路もテストする。
- **並行処理**: goroutine は起動元が終了を待つ（`errgroup` など）。投げっぱなしにしない。ロックが守る対象をフィールドの並びで分かるようにする。
- **外部コマンド**は `exec.CommandContext` に引数スライスで渡す。シェルを経由しない。
- **時間に依存する処理**は時計やポーリング間隔を注入できるようにし、テストで実時間の `Sleep` をしない（`testing/synctest` を使ってよい）。
- **OS 依存コード**は `_windows.go` / `_linux.go` に分け、`internal/agent/winsvc` と `targetserver/powershell` 以外は全 OS でビルド・テストできる状態を保つ。
- **テスト**: テーブル駆動、`t.Parallel()`、ヘルパーには `t.Helper()`。比較は `go-cmp`（proto は `protocmp`）。エラーの検証は `errors.Is` または `status.Code`。
- **依存の追加は最小限**にし、標準ライブラリを優先する。生成コードは手で編集せず、生成手順をリポジトリに置く。

## CSI

- **すべての RPC を冪等にする**。「あるべき状態か確認し、違えば作る」ensure 方式で実装する。既に完了している操作は成功を返す（存在しないボリュームの `DeleteVolume` / `ControllerUnpublishVolume` / `NodeUnstageVolume` / `NodeUnpublishVolume` は成功）。
- **エラーコードは CSI 仕様の表に厳密に従う**。サイドカーと kubelet はコードでリトライ可否を決めるため、想定内の状況に `Internal` を返さない。

  | 状況 | コード |
  |---|---|
  | 必須フィールドの欠落、非対応の capability / パラメータ | `InvalidArgument` |
  | 対象ボリュームが存在しない（Publish / Expand / Stage など） | `NotFound` |
  | 同名で非互換なボリュームが存在 | `AlreadyExists` |
  | 別ノードに公開済み、使用中の削除 | `FailedPrecondition` |
  | 同じボリュームへの操作が進行中 | `Aborted` |
  | 容量不足 | `ResourceExhausted` |
  | 要求容量が上限・下限の範囲外 | `OutOfRange` |
  | Agent に到達できない | `Unavailable` |

- **リクエストの検証は副作用の前に済ませる**。
- **ボリューム単位のロックは TryLock** で取り、取れなければ待たずに `Aborted` を返す。
- **途中失敗からリトライで必ず回復できる順序**で操作する。後始末に必要な情報は副作用の前に永続化する（例: `NodeStageVolume` はログイン前にステージ情報を書く）。
- **永続化される形式は後方互換を保つ**。`volume_id`、`publish_context`、ステージ情報ファイルは、古いバージョンが作ったものを新しいバージョンが読めなければならない。
- **実装した capability だけを広告する**。未実装の RPC は `Unimplemented` を返す。
- **Controller から Kubernetes API を呼ばない**（CO 非依存を保つ。`node_id` を IQN にしているのはこのため）。
- **シークレットをログに出さない**。リクエストをログに出すときは `protosanitizer.StripSecrets` を通す。
- **Node**: マウント操作は `k8s.io/mount-utils` を使う。デバイスは `/dev/sdX` ではなく `/dev/disk/by-path` で特定する。既存データのあるデバイスをフォーマットしない (`SafeFormatAndMount`)。`NodeUnpublishVolume` は target パスの削除まで行う。
- **csi-sanity が通ること**を維持する（`internal/driver/sanity_test.go` が `go test` の中で実行する）。

## Kubernetes コンポーネント

- **Kubernetes API の操作はサイドカーに任せる**。RBAC はサイドカーの upstream 定義を基にし、必要最小限にする。
- **グレースフルシャットダウン**: SIGTERM で `GracefulStop` し、タイムアウト後に強制停止する。起動時は残っている UNIX ソケットを削除する。
- **`Probe` は軽く保つ**。重い疎通確認を毎回行わない。
- **設定はフラグとマウントされたファイル**から読む。証明書はローテーションに備えて再読み込みできるようにする (`tls.Config.GetCertificate` / `GetClientCertificate`)。
- **バージョンスキューを前提にする**。ローリングアップデート中は Controller / Node Plugin / Agent のバージョンが揃わない。Agent の proto はフィールド番号の変更・再利用をせず、追加のみで拡張する。
- **最小権限**: `privileged` と `hostNetwork` は Node Plugin だけに限る。Controller は非 root、`readOnlyRootFilesystem`、capability 全 drop、`seccompProfile: RuntimeDefault` で動かす。
- **マニフェスト**: イメージは `latest` を使わずタグを固定する。リソースの requests / limits を付ける。Node Plugin の DaemonSet は全ノードで動くよう toleration を付け、`priorityClassName` は Node が `system-node-critical`、Controller が `system-cluster-critical`。`mountPropagation: Bidirectional` は kubelet ディレクトリだけに付ける。
- **ログは標準出力へ構造化して出す**。メトリクスは Prometheus 形式で公開する。

## Agent（Windows）

- **PowerShell スクリプトは固定文字列**とし、リクエスト由来の値をスクリプトに連結しない。パラメータは JSON で標準入力から渡す。
- **cmdlet のエラーメッセージを解析しない**（Windows の表示言語で変わる）。存在確認は事前の `Get-*` で行う。
- **管理メタデータの付いたリソースだけを操作する**。ファイルパスは設定済みプールの配下に収まることを検証してから使う。
- **入力は信頼境界で厳格に検証する**（名前は正規表現、サイズは上限）。Agent は `LocalSystem` で動くため、検証漏れはそのまま Windows Server の管理者権限での操作になる。
