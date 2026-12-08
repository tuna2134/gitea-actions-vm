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

環境変数を設定します。ブリッジを使う場合の例です。

```bash
export GAV_BRIDGE=br0

export GAV_IP_CIDR=10.20.0.0/24
export GAV_IP_RANGE=10.20.0.100-10.20.0.199
export GAV_IP_GATEWAY=10.20.0.1
export GAV_IP_DNS=10.20.0.1
# DHCP を使う場合は GAV_DHCP=true（上の IP 3 つは不要）

export GAV_BASE_IMAGE=/var/lib/libvirt/images/noble-server-cloudimg-amd64.img
export GAV_OS_ID=ubuntu24.04

export GAV_POOL_MODE=on-demand      # 既定。ジョブ開始時に VM を作成
export GAV_MAX_VMS=4                # 同時に存在できる VM の上限

export GAV_GITEA_URL=https://gitea.example.com
export GAV_RUNNER_REGISTRATION_TOKEN='<Gitea の登録トークン>'
export GAV_GITEA_WEBHOOK_SECRET='<ランダムな文字列>'
```

`GAV_BRIDGE` の代わりに `GAV_NETWORK=default` で libvirt ネットワークも使えます。
その場合、DHCP 範囲と `GAV_IP_RANGE` が重ならないようにしてください。

環境を診断してから起動します。

```console
$ gitea-actions-vm doctor
$ gitea-actions-vm serve
```

ブラウザで <http://127.0.0.1:8080> を開きます。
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
| qcow2 ファイルのパス | **コントローラ（ホスト）上** の qcow2 の絶対パス。URL ではありません |
| OS ID | osinfo-db の short-id（例 `ubuntu24.04`, `debian12`） |
| アーキテクチャ | `x86_64` / `aarch64` |
| 追加パッケージ | cloud-init で導入するパッケージ。OS ごとに名前が異なる場合に指定 |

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

## 5. Gitea に webhook を登録する

オンデマンドモードでは、Gitea の `workflow_job` webhook が VM 作成の合図になります。
Gitea の **システム / 組織 / リポジトリ** のいずれかの Webhook に登録してください。

| 項目 | 値 |
| --- | --- |
| Target URL | `http://<gitea-actions-vm のアドレス>:8080/api/v1/gitea/webhook` |
| HTTP Method | `POST` |
| Content Type | `application/json` |
| Secret | `GAV_GITEA_WEBHOOK_SECRET` と同じ値 |
| Trigger | `Workflow Job`（`workflow_job`） |

Gitea から `127.0.0.1` などの内部アドレスへ配信する場合は、Gitea の
`app.ini` に以下を追加して再起動します（SSRF 保護の許可リスト）。

```ini
[webhook]
ALLOWED_HOST_LIST = 127.0.0.1,192.168.122.1
```

Gitea の Webhook 画面には「Recent Deliveries」があるので、202 が返っているか
確認できます。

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
- `<GAV_STATE_DIR>/state.json` に永続化され、再起動しても保持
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
UI の設定は `catalog.json` に保存され、環境変数より優先されます。

---

## 8. 日常運用

### CLI

```console
$ gitea-actions-vm list                  # 管理下の VM
$ gitea-actions-vm create --profile standard --wait
$ gitea-actions-vm destroy <name>
$ gitea-actions-vm destroy --all
$ gitea-actions-vm doctor
$ gitea-actions-vm render --profile standard   # XML / cloud-init の確認
```

### ログ

- コントローラ: `serve` の標準出力（systemd なら `journalctl -u gitea-actions-vm`）
- Gitea: Webhook の Recent Deliveries、ジョブのログ
- ゲスト: `virsh console <vm>`（抜けるには `Ctrl-]`）
- cloud-init: VM 内の `/var/log/cloud-init-output.log`（SSH できる場合）

### ファイル

| パス | 内容 |
| --- | --- |
| `<GAV_STATE_DIR>/state.json` | VM 一覧と待機キュー |
| `<GAV_CATALOG_FILE>`（既定 `<state>/catalog.json`） | イメージ・プロファイル・モード・最大 VM 数 |

---

## 9. うまく動かないとき

| 症状 | 確認すること |
| --- | --- |
| ジョブが queued のまま | Gitea の Webhook が 202 を返しているか、Secret・`workflow_job` イベント・`ALLOWED_HOST_LIST` |
| ランナーが現れない | VM が起動しているか、ゲストから Gitea / `dl.gitea.com` に到達できるか、ラベルの一致 |
| VM が作られない | `doctor`、イメージパス、`GAV_MAX_VMS`、プロファイルの同時実行上限 |
| すぐに VM が消える | ジョブ完了による正常動作。`virsh console` で起動ログを確認 |
| API に接続できない | `serve` の起動、`GAV_HTTP_ADDR`、`GAV_HTTP_TOKEN` |

```console
$ gitea-actions-vm doctor
$ curl -s http://127.0.0.1:8080/api/v1/overview | jq
$ curl -s http://127.0.0.1:8080/api/v1/queue | jq
```

---

## 10. セキュリティ

- 管理 API は既定で `127.0.0.1:8080` にのみバインドされます。
- 外部公開する場合は `GAV_HTTP_TOKEN` と TLS 終端を必須にしてください。
- Gitea webhook は `GAV_GITEA_WEBHOOK_SECRET` による HMAC-SHA256 で検証します。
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
