# Windows Server のセットアップ

[English](setup-windows.md) | 日本語

Agent（`csi-winsrv-iscsi-agent`）を Windows Server に導入し、Windows サービスとして起動する手順。Kubernetes 側の手順は [setup-kubernetes_ja.md](setup-kubernetes_ja.md)。設計の背景は [design.md](design.md) の §7 と §10 を参照。

PowerShell のコマンドは、すべて**管理者として起動した PowerShell** で実行する。

## 1. iSCSI Target Server の役割を追加する

```powershell
Install-WindowsFeature FS-iSCSITarget-Server
```

## 2. Agent を配置する

[GitHub Releases](https://github.com/bear-san/csi-winsrv-iscsi/releases) から `csi-winsrv-iscsi-agent_<version>_windows_amd64.zip` を取得する。zip には `csi-winsrv-iscsi-agent.exe` と、設定例の `agent.example.yaml` が入っている。

リリース前の版を試すときは、リポジトリで以下のどちらかを実行してビルドする。

- `make build-agent`: `bin/csi-winsrv-iscsi-agent.exe` だけを作る。
- `make snapshot`: リリースと同じ zip を `dist/` に作る。

配置先は任意。以下では次の場所を前提とする。

| 用途 | パス |
|---|---|
| 実行ファイル | `C:\Program Files\csi-winsrv-iscsi\csi-winsrv-iscsi-agent.exe` |
| 設定ファイル | `C:\ProgramData\csi-winsrv-iscsi\agent.yaml`（`--config` を省略したときの既定値） |
| 証明書 | `C:\ProgramData\csi-winsrv-iscsi\tls\` |
| ログ | `C:\ProgramData\csi-winsrv-iscsi\agent.log` |

```powershell
New-Item -ItemType Directory -Force 'C:\Program Files\csi-winsrv-iscsi', 'C:\ProgramData\csi-winsrv-iscsi\tls'
Copy-Item .\csi-winsrv-iscsi-agent.exe 'C:\Program Files\csi-winsrv-iscsi\'
```

Agent は LocalSystem で動き、Windows Server の管理者権限で iSCSI Target Server を操作する。`C:\ProgramData\csi-winsrv-iscsi` の書き込み権限は Administrators と SYSTEM に限ること。

## 3. 証明書を配置する

Controller と Agent の間の通信には mTLS が必須で、平文では接続できない。次の 3 ファイルを `C:\ProgramData\csi-winsrv-iscsi\tls\` に置く。

| ファイル | 内容 |
|---|---|
| `server.crt`, `server.key` | Agent のサーバー証明書と秘密鍵（PEM）。DNS SAN または IP SAN に、Controller が接続に使う名前を含める（Controller 設定の `serverName`。省略時は `endpoint` のホスト部） |
| `ca.crt` | Controller のクライアント証明書を発行した CA（PEM） |

- Controller 側は、Agent のサーバー証明書を発行した CA を `caFile` に設定する。両方に同じ CA を使ってもよい。
- Controller のクライアント証明書の DNS SAN（または URI SAN）は、次の手順の `allowedClientNames` に一致していなければならない。Common Name は見ない。
- **ローテーション**: 証明書と鍵はハンドシェイクのたびに読み直すため、ファイルを置き換えるだけで次の接続から反映される。読み込みに失敗した場合は、直前に読めたものを使い続ける。

## 4. 設定ファイルを作る

`agent.example.yaml` を `C:\ProgramData\csi-winsrv-iscsi\agent.yaml` にコピーして編集する。全項目と既定値は [deploy/agent/agent.example.yaml](../deploy/agent/agent.example.yaml) を参照。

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

- **未知のキーはエラー**になる。綴りを間違えたキーが黙って既定値に置き換わるのを防ぐため。
- **`iscsi.portals`** には、Kubernetes のノードから届く IP アドレスとポートを書く。
  - IP アドレスで書くこと（ノードは `/dev/disk/by-path` のリンク名でデバイスを探し、そこには IP アドレスが入るため）。
  - 省略すると iSCSI Target Server の有効なポータルを自動検出する。ループバックとリンクローカルのアドレスは除く。
- **`pools`** は VHDX を置くディレクトリで、Agent 専用にする。
  - 起動時に作成される。
  - NTFS か ReFS のローカルボリュームに置く（ネットワークパスは不可）。
  - 先頭のプールが既定のプールになる。StorageClass の `pool` パラメータでほかのプールを選べる。
  - **名前は変えないこと**。プール名は volume_id に埋め込まれるため。
- **`log.file`** はサービスとして動かすときは必須（サービスの標準エラー出力は捨てられるため）。
- **`metrics`** は任意。[メトリクス](#メトリクス) を参照。

## 5. フォアグラウンドで動作を確認する

サービスとして登録する前に、手動で起動して設定を確かめる。

```powershell
& 'C:\Program Files\csi-winsrv-iscsi\csi-winsrv-iscsi-agent.exe' run --config C:\ProgramData\csi-winsrv-iscsi\agent.yaml
```

起動時に次を確認し、どれかに失敗するとエラーを表示して終了する。

1. 設定ファイルが正しいこと
2. iSCSI Target Server の役割が入っていて、`WinTarget` サービスが動いていること
3. ポータルが決まること
4. 証明書を読めること

ログに `agent started` と出れば成功。`Ctrl+C` で止める。

## 6. サービスとして登録・起動する

```powershell
& 'C:\Program Files\csi-winsrv-iscsi\csi-winsrv-iscsi-agent.exe' install --config C:\ProgramData\csi-winsrv-iscsi\agent.yaml
Start-Service csi-winsrv-iscsi-agent
Get-Service csi-winsrv-iscsi-agent
```

- **登録前の検証**: `install` は設定ファイルを検証してから登録する。誤りがあれば登録しない。
- **登録内容**: サービス名は `csi-winsrv-iscsi-agent`。LocalSystem で動き、OS の起動時に自動で開始する。
- **自動再起動**: 異常終了したときは 10 秒後に再起動する。失敗回数は 24 時間でリセットする。
- **記録先**: 起動と停止はイベントログ（Application、ソース名 `csi-winsrv-iscsi-agent`）にも記録される。詳細なログは `log.file` に出る。
- **パスの保存**: 登録時の `--config` のパスは絶対パスに変換して保存される。設定ファイルを移動したら登録し直す。

## 7. ファイアウォールを設定する

Agent のポートは Controller からだけ、iSCSI のポートは Kubernetes のノードからだけ受け付ける。

```powershell
New-NetFirewallRule -DisplayName 'csi-winsrv-iscsi agent' -Direction Inbound -Protocol TCP -LocalPort 9443 -RemoteAddress <Controller の送信元> -Action Allow
New-NetFirewallRule -DisplayName 'iSCSI target (csi-winsrv-iscsi)' -Direction Inbound -Protocol TCP -LocalPort 3260 -RemoteAddress <ノードのアドレス範囲> -Action Allow
```

既定では、アクセス制御は IQN だけに頼る。StorageClass で CHAP も必須にできる（[setup-kubernetes_ja.md](setup-kubernetes_ja.md#chap)）。設定は Agent がターゲットごとに行うので、Windows Server 側での作業はない。CHAP は iSCSI の通信を暗号化しないため、いずれの場合も通信はストレージ用に分離したネットワークに限ることを前提とする（[design.md](design.md) §8）。

## 運用

| 操作 | 方法 |
|---|---|
| バージョンの確認 | `csi-winsrv-iscsi-agent.exe version` |
| 設定の変更 | `agent.yaml` を編集して `Restart-Service csi-winsrv-iscsi-agent`。停止時は実行中の操作の完了を最大 30 秒待つ |
| 証明書の更新 | ファイルを置き換えるだけでよい（再起動は不要） |
| 更新（アップグレード） | `Stop-Service csi-winsrv-iscsi-agent` → exe を置き換え → `Start-Service csi-winsrv-iscsi-agent` |
| 削除 | `Stop-Service csi-winsrv-iscsi-agent` → `csi-winsrv-iscsi-agent.exe uninstall` |

Agent は自分が作ったターゲットと仮想ディスクだけを操作する（説明欄に `csi-winsrv-iscsi/v1` で始まる目印を付けている）。同じ Windows Server 上のほかの iSCSI ターゲットには触れない。

## メトリクス

`metrics.listen` を設定すると、Prometheus のメトリクスを平文 HTTP の `/metrics` で公開する。認証はないので、ファイアウォールで Prometheus からの接続だけを許可する。

```yaml
metrics:
  listen: "0.0.0.0:9820"
  refreshInterval: 1m
```

```powershell
New-NetFirewallRule -DisplayName 'csi-winsrv-iscsi agent metrics' -Direction Inbound -Protocol TCP -LocalPort 9820 -RemoteAddress <Prometheus のアドレス> -Action Allow
```

| メトリクス | 内容 |
|---|---|
| `csi_winsrv_iscsi_agent_grpc_requests_total`、`csi_winsrv_iscsi_agent_grpc_request_duration_seconds` | メソッド（とステータスコード）ごとの Agent API の呼び出し |
| `csi_winsrv_iscsi_agent_powershell_operation_duration_seconds` | 操作と結果（`ok`、`NotFound` などの失敗コード、`error`）ごとの PowerShell 操作の所要時間 |
| `csi_winsrv_iscsi_agent_volumes` | プールごとのボリューム数 |
| `csi_winsrv_iscsi_agent_pool_available_bytes` | 各プールがあるドライブの空き容量 |
| `csi_winsrv_iscsi_agent_inventory_refresh_errors_total`、`csi_winsrv_iscsi_agent_inventory_last_refresh_timestamp_seconds` | 上の 2 つを読み取るときの失敗回数と、最後に成功した時刻 |

- **更新間隔**: ボリューム数と空き容量は scrape のたびではなく、`refreshInterval`（既定 1 分）ごとに iSCSI Target Server から読み直す。読み取りのたびに PowerShell を起動するため。
- **空き容量**: ドライブ（`D:\` など）の空き容量。別のボリュームをマウントしたフォルダにプールを置いた場合は、マウント先ではなくドライブの値になる。

## トラブルシューティング

| 症状 | 確認すること |
|---|---|
| Controller の操作が `UNAVAILABLE` になる | サービスが起動しているか。ファイアウォールでポート 9443 が開いているか。サーバー証明書の SAN と Controller 設定の `serverName` が一致しているか |
| 接続はできるが拒否される | Controller のクライアント証明書の DNS SAN / URI SAN が `allowedClientNames` にあるか。`ca.crt` がその証明書を発行した CA か |
| 起動時に `WinTarget service is Stopped` と出る | `Start-Service WinTarget` で iSCSI Target サービスを起動する |
| サービスがすぐ止まる | イベントログの Application と `log.file` のエラー。`run` サブコマンドでフォアグラウンドで起動し、表示されるエラーを確認する |
| ノードからログインできない | ポート 3260 が開いているか。`iscsi.portals` がノードから届く IP アドレスか |
