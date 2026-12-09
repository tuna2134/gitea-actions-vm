# 利用ガイド（スクリーンショット付き）

Gitea Actions のジョブを **1 ジョブ = 1 台の使い捨て VM** で実行するための、
セットアップから日常運用までの手順です。

- 既定の **オンデマンドモード** では、ジョブが queued になったときに VM を作り、
  完了したら必ず削除します。
- 最大 VM 数を超えたジョブは **待機キュー** で順番待ちします。
- イメージと、ラベルごとのリソース（vCPU / メモリ / ディスク）を UI から管理できます。

![概要画面](management-ui-settings.png)

---

## 1. 必要なもの

| 種類 | 内容 |
| --- | --- |
| ホスト | Linux + libvirt（`qemu:///system`）+ QEMU/KVM |
| 権限 | libvirt のストレージプールを作成できるユーザー（通常 `libvirt` グループ） |
| osinfo | osinfo-db（`apt install osinfo-db` など） |
| イメージ | qcow2 の cloud image（Ubuntu / Debian など） |
| Gitea | 1.21 以上、Actions 有効、runner 登録トークン |
| ビルド | Go 1.26 以上、Node.js 20.9 以上（UI ビルド時のみ） |

```console
$ sudo apt install libvirt-daemon-system qemu-kvm osinfo-db
$ sudo usermod -aG libvirt "$USER"   # 再ログイン
```

cloud image の例:

```console
$ sudo curl -fL -o /var/lib/libvirt/images/noble-server-cloudimg-amd64.img \
    https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img
```

---

## 2. ビルドと起動

```console
$ make build
$ make ui          # ui/out を生成（初回は npm ci が走ります）
```

Web UI でイメージとラベル設定を登録するため、環境変数は最小限で済みます。

```bash
export GAV_STATE_DIR=/var/lib/gitea-actions-vm
export GAV_STORAGE_POOL=gitea-actions-vm
export GAV_STORAGE_DIR=/var/lib/libvirt/images/gitea-actions-vm

# Gitea の URL・登録トークン・webhook シークレットは起動後に
# 「概要」→「Gitea 連携」で設定できます（環境変数はフォールバック）。
# export GAV_GITEA_URL=https://gitea.example.com
# export GAV_RUNNER_REGISTRATION_TOKEN='<Gitea の登録トークン>'
# export GAV_GITEA_WEBHOOK_SECRET='<ランダムな文字列>'

# 任意: GAV_NETWORK=default / GAV_HTTP_TOKEN / GAV_OSINFO_DB / GAV_WEBHOOK_ADDR
```

イメージ・ブリッジ・IP レンジ・DHCP・モード・最大 VM 数・Gitea 連携は、起動後の
「イメージ」「ラベル設定」「概要」で設定します。
CLI だけで初期カタログを作りたい場合のみ、`GAV_BASE_IMAGE` / `GAV_OS_ID` /
`GAV_RUNNER_LABELS` / `GAV_IP_*` などを環境変数で指定できます。

環境を診断してから起動します。

```console
$ gitea-actions-vm doctor   # controller 停止中に実行（bbolt を開くため）
$ gitea-actions-vm run          # controller（bbolt / gRPC / webhook）
$ gitea-actions-vm serve        # 管理 API/UI（別ターミナル/サービス）
```

ブラウザで <http://127.0.0.1:8080> を開きます。`serve` は controller に
gRPC（`GAV_GRPC_ADDR` / `GAV_GRPC_TOKEN`）で接続します。
`GAV_HTTP_TOKEN` を設定した場合は、右上の「API トークン」から入力します。

> リモートから使う場合は `ssh -L 8080:127.0.0.1:8080 host` のような SSH トンネル、
> または TLS 終端 + `GAV_HTTP_TOKEN` を併用してください。

---

## 3. イメージを登録する

「イメージ」タブには、登録済みの cloud image が表示されます。

![イメージ一覧](management-ui-images.png)

「イメージを追加」を押すと次の画面が開きます。

![イメージ追加](usage-image-modal.png)

| フィールド | 説明 |
| --- | --- |
| ID | プロファイルから参照する識別子（例 `ubuntu24.04`） |
| 表示名 | 一覧表示用の名前 |
| qcow2 URL | `https://...` を指定するとコントローラがダウンロードしてキャッシュ |
| qcow2 ファイルのパス | **コントローラ（ホスト）上** の絶対パス。URL 指定時は空欄可 |
| OS ID | osinfo-db の short-id（例 `ubuntu24.04`, `debian12`） |
| アーキテクチャ | `x86_64` / `aarch64` |
| 追加パッケージ | cloud-init で導入するパッケージ。OS ごとに名前が異なる場合に指定 |
| Docker CE | 公式 `download.docker.com` リポジトリから Docker を導入 |
| パッケージ導入前 | git / nodejs 導入前に root で実行する任意のシェル |
| 追加セットアップ | パッケージ導入後に root で実行する任意のシェル |

URL の場合は `GAV_IMAGE_CACHE_DIR`（既定 `<GAV_STATE_DIR>/images`）に保存し、
qcow2 を検証してからカタログにローカルパスを記録します。同じ URL は再ダウンロード
しません。ダウンロードはコントローラ側で行われるため、信頼できる URL のみ登録して
ください（上限 20 GiB）。

git / nodejs の導入前に apt ミラーやプロキシを設定したい場合は
「パッケージ導入前スクリプト」を使います。cloud-init の `bootcmd` として
パッケージ導入より先に実行されます。

Docker を使う場合は「Docker CE を公式リポジトリからインストールする」を
チェックします。Debian/Ubuntu の cloud image が対象です。追加のツールは
「追加セットアップスクリプト」に root 実行のコマンドとして書けます。

`追加パッケージ` の例:

- Debian / Ubuntu: `libvirt-dev`, `libssl-dev`
- RHEL / Fedora: `libvirt-devel`, `openssl-devel`

空欄の場合は `GAV_CLOUD_INIT_PACKAGES`（既定 `git,nodejs`）が使われます。
QCow2 は追加時にヘッダを検証し、base image は libvirt のボリュームとして
一度だけアップロードされます。

---

## 4. ラベル設定（プロファイル）を作る

Gitea の `runs-on` ラベルごとに、使うイメージとリソースを決めます。

![ラベル設定](management-ui-profiles.png)

「ラベル設定を追加」を押します。

![ラベル設定の追加](usage-profile-modal.png)

| フィールド | 説明 |
| --- | --- |
| 名前 | プロファイル名（例 `standard`） |
| イメージ | 登録済みイメージ |
| Gitea ラベル | カンマ区切り。`ubuntu-24.04` は `ubuntu-24.04:host` に正規化されます |
| ブリッジ | このラベルの VM を接続する Linux ブリッジ（例 `br0`）。空欄なら `GAV_BRIDGE` / `GAV_NETWORK` |
| DHCP | 有効にすると IP を DHCP から取得（IP の 3 項目は不要） |
| IP CIDR / レンジ / ゲートウェイ | プロファイル専用の静的 IP 設定。3 つセットで指定し、空欄なら `GAV_IP_*` |
| DNS | 空欄ならゲートウェイ / `GAV_IP_DNS` |
| vCPU / メモリ / ディスク | `0` で osinfo の推奨値 |
| プールサイズ | on-demand では **同時実行の上限**、pool では **維持台数**（0 は無制限） |

`ブリッジ` を空欄にするとグローバル設定（`GAV_BRIDGE`、未設定なら
`GAV_NETWORK` の libvirt ネットワーク）を使います。IP 設定もプロファイルごとに
分けられ、CIDR・レンジ・ゲートウェイを 3 つとも空欄にすると `GAV_IP_*` を、
指定するとそのサブネットを使います。`DHCP` を有効にすると IP は DHCP サーバから
取得します。

ラベルを分ければ、同じ Gitea で「小型ラベル」「大型ラベル」を運用できます。

```text
ubuntu-24.04        → 1 vCPU / 1 GiB / 10 GiB
ubuntu-24.04-large  → 4 vCPU / 8 GiB / 40 GiB
```

---

## 5. Gitea 連携と webhook を設定する

Gitea 側の画面と UI 側の対応表は [gitea-integration.md](gitea-integration.md) を参照してください。

管理画面の「概要」→「Gitea 連携」で以下を設定します。

![Gitea 連携](management-ui-gitea.png)

- Gitea URL
- ランナー登録トークン（Gitea の Runners 画面で発行）
- Webhook シークレット（ランダム文字列）
- Webhook URL（公開 URL。空欄なら環境変数から自動、編集可）

webhook は管理 API（8080）ではなく **コントローラ専用の 8081 ポート** で受信します。
`GAV_WEBHOOK_ADDR` で変更でき、NAT/プロキシを使う場合は `GAV_WEBHOOK_URL` に
Gitea から見える URL を設定してください。

### Gitea に webhook を登録する

オンデマンドモードでは、Gitea の `workflow_job` webhook が VM 作成の合図になります。
Gitea の **システム / 組織 / リポジトリ** のいずれかの Webhook に登録してください。

| 項目 | 値 |
| --- | --- |
| Target URL | `http://<gitea-actions-vm のアドレス>:8081/webhook`（UI の「Gitea 連携」に表示） |
| HTTP Method | `POST` |
| Content Type | `application/json` |
| Secret | UI の「Gitea 連携」→「Webhook シークレット」と同じ値 |
| Trigger | `Workflow Job`（`workflow_job`） |

Gitea から `127.0.0.1` などの内部アドレスへ配信する場合は、Gitea の
`app.ini` に以下を追加して再起動します（SSRF 保護の許可リスト）。

```ini
[security]
ALLOWED_HOST_LIST = 127.0.0.1,192.168.122.1
```

Gitea の Webhook 画面には「Recent Deliveries」があるので、202 が返っているか
確認できます。署名シークレット未設定の場合、webhook は 503 を返します。

---

## 6. ワークフローを実行する

`runs-on` をプロファイルのラベルに合わせます。

```yaml
name: CI
on: [push]
jobs:
  test:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@v4
      - run: make test
```

push すると次の順番で動きます。

1. ジョブが queued になり、`workflow_job` webhook が届く
2. ラベルに一致するプロファイルの VM を作成（`jobId` を記録）
3. ゲストの ephemeral ランナーが登録され、ジョブを実行
4. `completed` webhook で VM を削除（ゲストの poweroff でも回収）

VM 一覧では、どのジョブがどの VM で動いているか確認できます。

![VM 一覧](management-ui.png)

### 待機キュー

`GAV_MAX_VMS` やプロファイルの同時実行上限に達すると、ジョブはキューで待機します。
空きが出ると次のジョブの VM が作成されます。

![待機キュー](management-ui-queue.png)

- 先入れ先出し（FIFO）
- controller の bbolt（`controller.db`）に永続化され、再起動しても保持
- `GET /api/v1/queue`、UI の「待機キュー」で確認可能
- VM 完了時にキューからも削除

---

## 7. モードと最大 VM 数

「概要」タブの「スケジューリング」で変更できます。

![スケジューリング設定](management-ui-settings.png)

| 設定 | 内容 |
| --- | --- |
| モード `on-demand` | ジョブ開始時に VM を作成、完了で削除（既定） |
| モード `pool` | 各プロファイルの `poolSize` 台を常時維持 |
| 最大 VM 数 | 全プロファイル合計の上限。`0` は無制限（既定 10） |

環境変数では `GAV_POOL_MODE` / `GAV_MAX_VMS` で指定します。
UI の設定は controller の bbolt（`controller.db`）に保存され、環境変数より優先されます。

---

## 8. 日常運用

### CLI

```console
$ gitea-actions-vm list                  # 管理下の VM
$ gitea-actions-vm create --profile standard --wait
$ gitea-actions-vm destroy <name>
$ gitea-actions-vm destroy --all
$ gitea-actions-vm doctor   # controller 停止中に実行（bbolt を開くため）
$ gitea-actions-vm render --profile standard   # XML / cloud-init の確認
```

### ログ

- コントローラ: `run` の標準出力（systemd なら `journalctl -u gitea-actions-vm`）
- Gitea: Webhook の Recent Deliveries、ジョブのログ
- ゲスト: `virsh console <vm>`（抜けるには `Ctrl-]`）
- cloud-init: VM 内の `/var/log/cloud-init-output.log`（SSH できる場合）

### ファイル

| パス | 内容 |
| --- | --- |
| `<GAV_DB_FILE>`（既定 `<state>/controller.db`） | controller が所有する bbolt。イメージ・プロファイル・Gitea 設定・VM 一覧・待機キュー（0600） |
| `<GAV_CATALOG_FILE>`（旧 `<state>/catalog.json`） | 既存 JSON がある場合の初回インポート専用 |
| `<GAV_IMAGE_CACHE_DIR>`（既定 `<state>/images`） | URL から取得した qcow2 |

設定は controller が `GAV_STATE_DIR` 配下の bbolt に保存し、再起動後も維持されます。
`controller.db` は 0600 で、Gitea のトークン／シークレットもここに入るため
ファイル権限とバックアップに注意してください。既存の `catalog.json` / `state.json` は
bbolt が空の初回起動時に一度だけインポートされます。環境変数は初回シードと
Gitea 設定のフォールバックで、UI で保存した値が優先されます。

---

## 9. うまく動かないとき

| 症状 | 確認すること |
| --- | --- |
| ジョブが queued のまま | Gitea の Webhook が 202 を返しているか、Secret・`workflow_job` イベント・`ALLOWED_HOST_LIST` |
| ランナーが現れない | VM が起動しているか、ゲストから Gitea / `dl.gitea.com` に到達できるか、ラベルの一致 |
| VM が作られない | `doctor`、イメージパス、`GAV_MAX_VMS`、プロファイルの同時実行上限 |
| すぐに VM が消える | ジョブ完了による正常動作。`virsh console` で起動ログを確認 |
| API に接続できない | `serve` と `run` の起動、`GAV_HTTP_ADDR`、`GAV_GRPC_ADDR` / `GAV_GRPC_TOKEN` |

```console
$ gitea-actions-vm doctor   # controller 停止中に実行（bbolt を開くため）
$ curl -s http://127.0.0.1:8080/api/v1/overview | jq
$ curl -s http://127.0.0.1:8080/api/v1/queue | jq
```

---

## 10. セキュリティ

- 管理 API は既定で `127.0.0.1:8080`、controller gRPC は `127.0.0.1:9090` に
  のみバインドされます。`GAV_GRPC_TOKEN` を `run`/`serve` で共有してください。
- 外部公開する場合は `GAV_HTTP_TOKEN` と TLS 終端を必須にしてください。
- Gitea webhook は UI の「Gitea 連携」で設定したシークレット（または
  `GAV_GITEA_WEBHOOK_SECRET`）による HMAC-SHA256 で検証します。
- 登録トークンは VM の seed に含まれます。最小権限のトークンを使い、
  必要に応じてローテーションしてください。
- 信頼できないリポジトリでは `GAV_RUNNER_SUDO=false` を検討してください。

---

## 11. 片付け

```console
$ gitea-actions-vm destroy --all    # 管理下 VM とボリュームを削除
$ sudo systemctl stop gitea-actions-vm
```

ストレージプール（既定 `gitea-actions-vm`）と base image ボリュームは残るため、
不要なら `virsh vol-list --pool gitea-actions-vm` で確認して削除します。
