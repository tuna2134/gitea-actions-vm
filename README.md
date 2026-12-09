# gitea-actions-vm

Gitea Actions のジョブを **1 ジョブ = 1 台の使い捨て VM** で実行するための、
libvirt ベースのランナー VM コントローラです。

- [osinfo-go](https://github.com/tuna2134/osinfo-go) で osinfo-db から OS プロファイル
  （マシンタイプ・CPU・推奨メモリ/ディスク・virtio デバイスなど）を解決し、
- [libvirt.org/go/libvirt](https://pkg.go.dev/libvirt.org/go/libvirt) で
  ストレージプール／ボリューム／ドメインを作成・起動・削除し、
- [libvirt.org/go/libvirtxml](https://pkg.go.dev/libvirt.org/go/libvirtxml) で
  ドメイン XML を組み立てます。

cloud-init の NoCloud シードは
[go-diskfs](https://pkg.go.dev/github.com/diskfs/go-diskfs) で ISO9660
（volume label `cidata`）として生成し、[go-yaml](https://pkg.go.dev/gopkg.in/yaml.v3)
で `meta-data` / `user-data` / `network-config` を生成します。
シードも **libvirt のストレージボリュームとしてアップロード** して管理します。

```
┌────────────────────────────── ホスト ──────────────────────────────┐
│ gitea-actions-vm (このプログラム)                                  │
│  ・libvirt storage pool に base cloud image を volume として upload │
│  ・qcow2 volume を backing store 付きで作成し、libvirt で resize    │
│  ・cloud-init seed ISO を volume として upload                      │
│  ・ドメイン定義 → 起動 → (ジョブ終了) → 削除 → 次の VM を補充       │
│                                                                    │
│  libvirt ── bridge (GAV_BRIDGE) または network (GAV_NETWORK)       │
│              │                                                     │
│              ▼                                                     │
│   ┌──────────────── 使い捨て VM ────────────────┐                 │
│   │ cloud-init: 静的 IP / MAC / SSH 鍵          │                 │
│   │ gitea-runner を install                     │                 │
│   │ `register --ephemeral` → `daemon`           │                 │
│   │ 1 ジョブ実行 → daemon 終了 → 自動 poweroff  │                 │
│   └─────────────────────────────────────────────┘                 │
└────────────────────────────────────────────────────────────────────┘
```

## 特徴

- **1 ジョブ 1 VM**。既定のオンデマンドモードでは、Gitea でジョブが queued に
  なった時点で VM を作成し、ジョブ完了（webhook）で必ず削除します。
- **最大 VM 数**（`GAV_MAX_VMS` / UI）で同時に存在する VM を制限できます。

> スクリーンショット付きのセットアップ・操作用ガイドは
> [docs/usage.md](docs/usage.md) を参照してください。
> Gitea 側（ランナートークン・webhook）と UI 側の対応は
> [docs/gitea-integration.md](docs/gitea-integration.md) にまとめています。
- **ephemeral runner**（`register --ephemeral`）を使うため、1 台の VM は
  1 ジョブしか受信しません。ジョブ割り当て時にランナー資格情報は失効します。
- **IP レンジ・DHCP・ブリッジ**をラベル（プロファイル）ごとに UI で指定できます
  （グローバル既定として `GAV_BRIDGE` / `GAV_NETWORK` / `GAV_IP_*` も利用可能）。
- ストレージはすべて libvirt 管理:
  base image は volume としてアップロードし、VM ごとのディスクは
  backing store 付き qcow2 volume を `StorageVol.Resize` で拡張、
  cloud-init seed も ISO volume としてアップロード。
- 状態は JSON に永続化され、コントローラ再起動時は既存 VM を引き継ぎます
  （ジョブ実行中の VM を勝手に消しません）。
- `render` で libvirt に触れずに生成物を確認、`doctor` で環境を診断できます。
- **管理 UI**（Next.js の static export + Chakra UI）で VM の一覧・作成・削除・
  Reconcile をブラウザから操作できます。

## 必要なもの

ホスト:

- Linux + libvirt（`qemu:///system`）と QEMU/KVM
- libvirt のストレージプールを作成・起動できる権限（通常は `libvirt` グループ）
- `osinfo-db`（`apt install osinfo-db` / `dnf install osinfo-db`、
  または osinfo-db の git checkout を `GAV_OSINFO_DB` で指定）
- qcow2 の cloud image（Ubuntu / Debian など）
- Go 1.26 以上（ビルドする場合）

ゲスト（cloud image 内）:

- cloud-init（NoCloud datasource）— Ubuntu/Debian の cloud image は標準対応
- `bash`、`runuser`、`curl` または `wget` または `python3`
- `git` と `nodejs`（cloud-init が既定で apt から導入します。
  エアギャップ環境ではイメージに同梱し、`GAV_CLOUD_INIT_PACKAGES=` で無効化してください）
- Gitea と `dl.gitea.com` へ到達できるネットワーク
  （ランナーバイナリをイメージに同梱する場合は不要。後述）

Gitea:

- Gitea 1.21 以上、Actions 有効
- runner 登録トークン（インスタンス／組織／リポジトリ単位）
- ワークフローの `runs-on` と一致するラベル

## ビルド

```console
$ make build          # bin/gitea-actions-vm
$ make test           # 単体テスト
$ make vet
$ sudo install -m 0755 bin/gitea-actions-vm /usr/local/bin/   # 任意
```

## クイックスタート（Web UI）

管理 UI でイメージとラベル設定を登録するため、環境変数は最小限で済みます。
cloud image だけはホストに用意してください（UI でパスを指定します）。

```bash
# cloud image を用意（UI でこのパスを登録）
sudo curl -fL -o /var/lib/libvirt/images/noble-server-cloudimg-amd64.img \
  https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img

export GAV_STATE_DIR=/var/lib/gitea-actions-vm
export GAV_STORAGE_POOL=gitea-actions-vm
export GAV_STORAGE_DIR=/var/lib/libvirt/images/gitea-actions-vm

# Gitea の URL・登録トークン・webhook シークレットは起動後に
# 「概要」→「Gitea 連携」で設定できます（環境変数はフォールバック）。
# export GAV_GITEA_URL=https://gitea.example.com
# export GAV_RUNNER_REGISTRATION_TOKEN='<Gitea の登録トークン>'
# export GAV_GITEA_WEBHOOK_SECRET='<ランダムな文字列>'

# 任意: GAV_HTTP_TOKEN / GAV_NETWORK / GAV_OSINFO_DB / GAV_WEBHOOK_ADDR など
gitea-actions-vm doctor
gitea-actions-vm run          # ターミナル1: controller（bbolt / gRPC / webhook）
gitea-actions-vm serve        # ターミナル2: 管理 UI/API（http://127.0.0.1:8080）
```

ブラウザで管理画面を開き、次の順に設定します。

1. **イメージ** →「イメージを追加」
   - パス: `/var/lib/libvirt/images/noble-server-cloudimg-amd64.img`
   - OS ID: `ubuntu24.04`
   - 追加パッケージ: 必要なら `git, nodejs` など
2. **ラベル設定** →「ラベル設定を追加」
   - Gitea ラベル: `ubuntu-24.04`
   - ブリッジ: 使うホストブリッジ（例 `br0`）。libvirt ネットワークなら空欄
   - IP CIDR / レンジ / ゲートウェイ: そのブリッジのセグメント
   - または「DHCP を使う」を有効化
3. 「概要」→「Gitea 連携」で URL・登録トークン・webhook シークレットを設定
4. Gitea に `workflow_job` webhook を登録（[Gitea webhook の設定](#gitea-webhook-の設定オンデマンドモード)）

以降は `runs-on` をプロファイルのラベルに合わせて push するだけです。
VM はジョブが queued になるまで起動しません。

![管理 UI](docs/management-ui.png)

### 初期カタログを環境変数で作る場合（任意）

CLI だけで運用する場合や、初回起動時に `default` プロファイルを自動作成したい場合は、
次の環境変数も使えます。**一度カタログができると UI の設定が優先** です。

```bash
export GAV_BRIDGE=br0
export GAV_IP_CIDR=10.20.0.0/24
export GAV_IP_RANGE=10.20.0.100-10.20.0.199
export GAV_IP_GATEWAY=10.20.0.1
export GAV_BASE_IMAGE=/var/lib/libvirt/images/noble-server-cloudimg-amd64.img
export GAV_OS_ID=ubuntu24.04
export GAV_RUNNER_LABELS='ubuntu-24.04:host'
export GAV_POOL_MODE=on-demand
export GAV_MAX_VMS=2

gitea-actions-vm run
```

### ブリッジについて

`GAV_BRIDGE` は **ホストに既に存在する Linux ブリッジ**（例 `br0`）を指定します。
ブリッジの作成方法はディストリビューションやネットワーク管理方式によって異なるため、
このツールでは作成しません。次のように確認できます。

```console
$ ip link show type bridge
$ bridge link show
```

VM を外部ネットワークへつなぐ場合は、ブリッジを上流 NIC に収容するか、
ホスト側でルーティング／NAT を設定してください。ホストとゲストだけが通信できれば
よい場合は、ブリッジにホスト側 IP（`GAV_IP_GATEWAY`）を付けておけば十分です。

libvirt ネットワークを使う場合は、未起動なら起動しておきます。

```console
$ virsh net-start default     # 既に active なら不要
$ virsh net-list --all
```

## （任意）libvirt ネットワークで初期カタログを作る

ホストブリッジを用意したくない場合は、libvirt の NAT ネットワークを使えます。
以下の環境変数は初期カタログのシードです（UI で設定する場合は不要）。

```bash
export GAV_NETWORK=default
export GAV_IP_CIDR=192.168.122.0/24
export GAV_IP_RANGE=192.168.122.150-192.168.122.199
export GAV_IP_GATEWAY=192.168.122.1
export GAV_IP_DNS=192.168.122.1
export GAV_BASE_IMAGE=/var/lib/libvirt/images/noble-server-cloudimg-amd64.img
export GAV_POOL_SIZE=2
export GAV_GITEA_URL=https://gitea.example.com
export GAV_RUNNER_REGISTRATION_TOKEN='<token>'
export GAV_RUNNER_LABELS='ubuntu-24.04:host'
export GAV_GITEA_WEBHOOK_SECRET='<ランダムな文字列>'

gitea-actions-vm doctor
gitea-actions-vm run
```

> **注意**: `default` ネットワークの DHCP 範囲（既定 `192.168.122.2-254`）と
> `GAV_IP_RANGE` が重なると、同じ IP が DHCP で他の VM に割り当てられる可能性が
> あります。`virsh net-edit default` で DHCP 範囲を狭めるか、`GAV_IP_RANGE` を
> DHCP 範囲外にしてください（ブリッジ利用時は DHCP サーバの有無に合わせてください）。

## アーキテクチャ

```
MGMT UI (browser)
    │ HTTP
    ▼
gitea-actions-vm serve (8080)  ── gRPC ──▶  gitea-actions-vm run
   管理 API / static UI                     controller
                                              ├─ bbolt (controller.db)
                                              ├─ webhook listener (8081)
                                              └─ libvirt / VM lifecycle
```

- `run` が唯一の状態所有者です。カタログ・Gitea 設定・VM 状態・待機キューは
  bbolt の `controller.db` に保存します。
- `serve` は DB を開かず、gRPC クライアントとして管理 API/UI を提供します。
- CLI の `list` / `create` / `destroy` / `render` も gRPC 経由です。
- webhook は controller が専用ポート（既定 8081）で受けます。管理 API は受けません。

## 動作の流れ

### オンデマンドモード（既定: `GAV_POOL_MODE=on-demand`）

1. Gitea でジョブが queued になると、`workflow_job` webhook が
   コントローラの webhook リスナー（既定 `127.0.0.1:8081`、`POST /webhook`）に
   届きます（HMAC 署名を検証）。
2. ジョブのラベルに一致するプロファイルを選び、保留キューに入れます。
3. 最大 VM 数（`maxVms`）とプロファイルの同時実行上限（`poolSize`、0 は無制限）
   の範囲で VM を作成し、状態に `jobId` / `runId` / リポジトリを記録します。
4. ゲストの ephemeral ランナーが登録され、1 ジョブを実行します。
5. ジョブの `completed` webhook で **その VM を即座に削除**します。
   ゲストの poweroff を検知した回収、`GAV_MAX_LIFETIME` による強制回収も
   フォールバックとして動作するため、VM が残り続けることはありません。

VM はジョブが来るまで 1 台も起動しません。ラベルごとのリソースは
「ラベル設定（プロファイル）」で指定します。

### 待機キュー

最大 VM 数（`maxVms`）やプロファイルの同時実行数に達した場合、ジョブは
**先入れ先出しのキュー** で待機します。空きが出ると次のジョブの VM が作成されます。

![待機キュー](docs/management-ui-queue.png)

- キューは controller の bbolt（`controller.db`）に永続化され、
  コントローラを再起動しても保持されます。
- 状態に `jobId` を記録するため、再起動後も実行中 VM とキューの重複は発生しません。
- `completed` webhook でキューからも削除されます。
- UI の「ランナー VM」タブに順番・ジョブ ID・リポジトリ・ラベル・待機時間を表示し、
  `GET /api/v1/queue` でも取得できます。
- コントローラが停止している間にジョブが完了した場合、キューに残った項目が
  後から VM を作る可能性があります。その VM はジョブを取れず
  `GAV_MAX_LIFETIME` で回収されます。

### プールモード（`GAV_POOL_MODE=pool`）

1. 起動時に各プロファイルの `poolSize` 台の VM を維持します。
2. 各 VM は ephemeral ランナーとして登録され、1 ジョブ実行後に poweroff します。
3. コントローラが停止した VM を削除し、次の VM を補充します（最大 VM 数で上限）。
4. `GAV_MAX_LIFETIME` を超えた VM はジョブの有無に関わらず回収します。

どちらのモードでも、VM 作成時は base image を content fingerprint 付きの
libvirt volume にアップロード（同一イメージは再利用）し、qcow2 volume を
backing store 付きで作成して `StorageVol.Resize` でプロファイルの
`diskGb`（0 なら osinfo 推奨値）まで拡張します。cloud-init seed は ISO9660 の
volume としてアップロードし、読み取り専用の virtio ディスク（vdb）で接続します。

### ストレージの実装メモ

- base image は初回に libvirt のストレージボリュームとしてアップロードし、
  内容の fingerprint をボリューム名に含めます（同じイメージは再利用、差し替えは
  別ボリューム）。アップロードは `StorageVol.Upload` のストリームで行います。
- VM のルートディスクは base を backing store にした qcow2 ボリュームを
  `StorageVolCreateXML` で作成し、`StorageVol.Resize` で
  `GAV_DISK_GB`（未指定なら osinfo 推奨値）まで拡張します。
- base ボリュームだけは QEMU ユーザー（`libvirt-qemu`）から読めるよう **0644** で
  作成します。libvirt はドメインが参照するボリュームは起動時に chown しますが、
  backing file は自動では chown しないためです。
- ドメイン XML ではボリュームを `<disk type='file'>`（ボリュームのパス）として
  参照します。`<disk type='volume'>` の場合、AppArmor の per-domain プロファイルに
  backing chain が含まれず、QEMU が base image を開けない環境があるためです
  （Ubuntu の AppArmor で確認）。ストレージの作成・削除・resize 自体はすべて
  libvirt のボリューム API で行っています。
- cloud-init seed も ISO9660 の volume としてアップロードし、読み取り専用の
  **virtio ディスク（vdb）** として接続します。Debian/Ubuntu の cloud カーネルは
  AHCI を積んでおらず SATA CD-ROM が見えないためです。cloud-init の NoCloud は
  ラベル `cidata` を持つブロックデバイスを探すので、virtio ディスクでも動作します
  （実機で `DataSourceNoCloud [seed=/dev/vdb]` を確認済み）。

## 環境変数

`GAV_` 接頭辞の環境変数で設定します。

**Web UI を使う場合、イメージ・プロファイル・ブリッジ・IP レンジ・DHCP・
モード・最大 VM 数は UI で管理できます。** 必須なのは libvirt/ストレージと
Gitea 接続設定だけです。以下の表の初期カタログ用変数は、CLI だけで運用する場合や
初回起動時に `default` プロファイルを作る場合の任意設定です。

### libvirt / ストレージ

| 変数 | 既定値 | 説明 |
| --- | --- | --- |
| `GAV_LIBVIRT_URI` | `qemu:///system` | libvirt 接続 URI |
| `GAV_STATE_DIR` | `/var/lib/gitea-actions-vm` | controller の状態・DB・イメージキャッシュの保存先 |
| `GAV_DB_FILE` | `<GAV_STATE_DIR>/controller.db` | controller が所有する bbolt データベース |
| `GAV_CATALOG_FILE` | `<GAV_STATE_DIR>/catalog.json` | 旧 JSON カタログ。bbolt が空のとき一度だけインポート |
| `GAV_IMAGE_CACHE_DIR` | `<GAV_STATE_DIR>/images` | URL から取得した cloud image のキャッシュ先 |
| `GAV_STORAGE_POOL` | `gitea-actions-vm` | 使用する libvirt ストレージプール名。無ければ dir プールとして作成 |
| `GAV_STORAGE_DIR` | `/var/lib/libvirt/images/gitea-actions-vm` | プールのターゲットディレクトリ |
| `GAV_DOMAIN_PREFIX` | `gav` | ドメイン名の接頭辞（`gav-xxxxxxxx`） |
| `GAV_DOMAIN_TYPE` | `kvm` | `kvm` または `qemu` |
| `GAV_BASE_IMAGE` | （空） | 初期カタログに登録する qcow2 cloud image パス。UI で追加する場合は不要 |
| `GAV_OSINFO_DB` | 自動検出 | osinfo-db のディレクトリ（`/usr/share/osinfo` など） |
| `GAV_OS_ID` | `ubuntu24.04` | 初期カタログの osinfo short-id（例: `debian12`） |
| `GAV_ARCH` | ホスト | ゲストアーキテクチャ（`amd64` / `arm64` など） |
| `GAV_MEMORY_MB` | osinfo 推奨 | 初期プロファイルのメモリ（MiB） |
| `GAV_VCPUS` | osinfo 推奨 | 初期プロファイルの vCPU 数 |
| `GAV_DISK_GB` | osinfo 推奨 | 初期プロファイルのディスク容量（GiB） |

### ネットワーク / IP 割り当て

| 変数 | 既定値 | 説明 |
| --- | --- | --- |
| `GAV_BRIDGE` | （空） | 既定のホストブリッジ。プロファイルの `bridge` が設定されていればそちらが優先 |
| `GAV_NETWORK` | `default` | `GAV_BRIDGE` が空のときに使う libvirt ネットワーク名 |
| `GAV_DHCP` | `false` | グローバル既定を DHCP にする。プロファイルの `dhcp` で個別に上書き可 |
| `GAV_IP_CIDR` | （空） | グローバル既定の IPv4 サブネット（例 `10.20.0.0/24`）。プロファイルで上書き可 |
| `GAV_IP_RANGE` | （空） | グローバル既定の IP 範囲（`10.20.0.100-10.20.0.199`）。プロファイルで上書き可 |
| `GAV_IP_GATEWAY` | （空） | グローバル既定のデフォルトゲートウェイ。プロファイルで上書き可 |
| `GAV_IP_DNS` | ゲートウェイ | DNS サーバ（カンマ区切り）。プロファイルで上書き可 |
| `GAV_IP_EXCLUDE` | （空） | 割り当て禁止 IP（カンマ区切り） |
| `GAV_MAC_PREFIX` | `52:54:00` | MAC の先頭 3 オクテット |
| `GAV_NIC_MODEL` | osinfo 依存 | NIC モデル（通常 `virtio`） |
| `GAV_MTU` | 0（既定） | ゲスト NIC の MTU |

既定では IP は cloud-init の network-config v2 で **静的設定**されます。
`GAV_DHCP=true`、またはプロファイルの `dhcp` を有効にすると DHCP を使います。
MAC は静的 IP では `GAV_MAC_PREFIX` + IP の下位 3 オクテット（例 `10.20.0.100` →
`52:54:00:00:00:64`）、DHCP では VM 名から決定的に生成します。IPv4 のみ対応しています。

### プール制御

| 変数 | 既定値 | 説明 |
| --- | --- | --- |
| `GAV_POOL_MODE` | `on-demand` | 初期設定。UI の「スケジューリング」で変更可（`on-demand` / `pool`） |
| `GAV_MAX_VMS` | `10` | 同時に存在できる VM の最大数（0 で無制限）。UI の「設定」からも変更可 |
| `GAV_POOL_SIZE` | `1` | 初期 `default` プロファイルの台数のみ。UI 使用時は不要 |
| `GAV_RECONCILE_INTERVAL` | `5s` | 監視・補充の間隔 |
| `GAV_MAX_LIFETIME` | `6h` | VM の最大寿命。超えたらジョブ中でも回収 |
| `GAV_SHUTDOWN_GRACE` | `60s` | 削除時の ACPI shutdown 待ち時間 |

### Gitea ランナー

| 変数 | 既定値 | 説明 |
| --- | --- | --- |
| `GAV_GITEA_URL` | （空） | Gitea URL のフォールバック。UI の「Gitea 連携」が優先 |
| `GAV_GITEA_WEBHOOK_SECRET` | （空） | webhook 署名シークレットのフォールバック。UI 設定が優先 |
| `GAV_RUNNER_REGISTRATION_TOKEN` | （空） | 登録トークンのフォールバック。UI 設定が優先。`GITEA_RUNNER_REGISTRATION_TOKEN` も可 |
| `GAV_RUNNER_LABELS` | （空） | 初期 `default` プロファイルのラベルのみ。UI 使用時は不要 |
| `GAV_RUNNER_VERSION` | `5.2.0` | gitea-runner のバージョン（ダウンロード URL に使用） |
| `GAV_RUNNER_DOWNLOAD_URL` | 自動生成 | バイナリの URL を明示指定。UI 管理の Gitea 設定でもバージョン／ゲスト arch から自動生成 |
| `GAV_RUNNER_SHA256` | （空） | ダウンロードしたバイナリの SHA-256（検証する場合） |
| `GAV_RUNNER_BINARY` | `gitea-runner` | ゲスト内の実行ファイル名 |
| `GAV_RUNNER_INSTALL_DIR` | `/usr/local/bin` | インストール先 |
| `GAV_RUNNER_USER` | `runner` | ジョブを実行するユーザー。`root` も指定可 |
| `GAV_RUNNER_WORK_DIR` | `/var/lib/gitea-runner` | ランナーのホーム／作業ディレクトリ |
| `GAV_RUNNER_TIMEOUT` | `3h` | ランナーの 1 ジョブタイムアウト |
| `GAV_RUNNER_EPHEMERAL` | `true` | `register --ephemeral` を付ける |
| `GAV_RUNNER_SUDO` | `true` | 非 root ランナーに NOPASSWD sudo を付与（root 指定時は無効） |
| `GAV_RUNNER_INSECURE` | `false` | Gitea の TLS 検証をスキップ |
| `GAV_RUNNER_DISABLE_CACHE` | `true` | ランナーのキャッシュサーバを無効化 |
| `GAV_RUNNER_EXTRA_ARGS` | （空） | `daemon` に追加する引数 |
| `GAV_CLOUD_INIT_PACKAGES` | `git,nodejs` | イメージに追加パッケージが未設定のときに cloud-init が apt で導入する既定パッケージ（空文字で無効） |
| `GAV_CLOUD_INIT_PACKAGE_UPDATE` | `true` | パッケージ導入前に `apt-get update` するか |

### その他

| 変数 | 既定値 | 説明 |
| --- | --- | --- |
| `GAV_SSH_KEY_FILE` | （空） | `runner` ユーザーに登録する公開鍵ファイル |
| `GAV_SSH_AUTHORIZED_KEYS` | （空） | 公開鍵を直接指定（カンマ区切り） |
| `GAV_JOB_SCRIPT` | （空） | Gitea の代わりに VM 内で実行するスクリプト（テスト用。実行後に poweroff） |
| `GAV_DEBUG_HOLD` | `false` | ブートストラップ終了後も VM を止めずに保持（`/var/log/gav-bootstrap.log` の調査用） |
| `GAV_HTTP_ADDR` | `127.0.0.1:8080` | `serve` の待ち受けアドレス |
| `GAV_UI_DIR` | `ui/out` | エクスポート済み UI のディレクトリ |
| `GAV_HTTP_TOKEN` | （空） | 管理 API の Bearer トークン |
| `GAV_LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |

`GAV_JOB_SCRIPT` を指定すると、ランナー登録は行わずにそのスクリプトを
`runner` ユーザーで実行し、終了後に poweroff します。統合テストや
単発の動作確認に便利です。

## コマンド

```console
$ gitea-actions-vm run              # controller（bbolt/gRPC/webhook）を常駐
$ gitea-actions-vm serve            # 管理 API/UI（http://127.0.0.1:8080）。run が必要
$ gitea-actions-vm run --once       # 1 回だけ reconcile して終了（VM は残る）
$ gitea-actions-vm create --wait    # controller に 1 台作成させる（要 run）
$ gitea-actions-vm create --profile large   # プロファイルを指定して作成
$ gitea-actions-vm list             # controller から VM 一覧を取得（--json も可）
$ gitea-actions-vm destroy <name>   # 1 台削除（--all で全台）
$ gitea-actions-vm render           # controller のカタログから XML/cloud-init を表示
$ gitea-actions-vm doctor           # 環境診断（controller 停止中に実行）
$ gitea-actions-vm env              # 実効設定（トークンはマスク）
```

`render` は `--only domain` / `--only seed`、`--show-secrets` をサポートします。
生成物の確認や、Issue 報告時の添付に使えます。

## Gitea webhook の設定（オンデマンドモード）

リポジトリ／組織／インスタンス全体のどのスコープでも設定できます。
インスタンス全体（System Webhook）の手順とスクリーンショットは
[docs/gitea-integration.md](docs/gitea-integration.md) を参照してください。

`GAV_POOL_MODE=on-demand` では、Gitea の `workflow_job` webhook が VM 作成の
トリガーになります。Gitea の **システム / 組織 / リポジトリ** いずれかの
Webhook に以下を登録してください。

| 項目 | 値 |
| --- | --- |
| Target URL | `http://<gitea-actions-vm のアドレス>:8081/webhook`（UI の「Gitea 連携」に表示） |
| HTTP Method | `POST` |
| POST Content Type | `application/json` |
| Secret | UI の「Webhook シークレット」と同じ値 |
| Trigger On | `Workflow Job`（`workflow_job`） |

Gitea の Webhook 設定で「Workflow Job」イベントを有効にしてください。
`gitea-actions-vm` は次のように処理します。

- `queued`: ラベルに一致するプロファイルがあれば、VM を保留キューへ
- `completed`: その `jobId` の VM を削除
- それ以外: 無視

署名は `X-Gitea-Signature`（HMAC-SHA256）で検証します。Gitea から
`127.0.0.1` などの内部アドレスへ配信する場合、Gitea 側の
`[security] ALLOWED_HOST_LIST`（Gitea 28 以降。旧版は `[webhook]`）に
そのアドレスを追加する必要があります（Gitea の SSRF 保護）。

webhook は管理 API ではなく **controller（`gitea-actions-vm run`）** が
専用ポートで待ち受けます。`serve` は webhook を受けません。
待ち受け先は `GAV_WEBHOOK_ADDR`（既定 `127.0.0.1:8081`）、Gitea に見せる
公開 URL は UI の「Webhook URL」で変更できます（空欄なら `GAV_WEBHOOK_URL` または
`GAV_WEBHOOK_ADDR` から自動生成）。

UI の「概要」→「Gitea 連携」で Webhook URL を編集・確認できます。

![Gitea 連携](docs/management-ui-gitea.png)

![スケジューリング設定](docs/management-ui-settings.png)

## イメージとラベル設定（プロファイル）

管理 UI の「イメージ」「ラベル設定」タブ（API は `/api/v1/images`・`/api/v1/profiles`）で、
cloud image と **Gitea ラベルごとのリソース** を管理できます。

![ラベル設定](docs/management-ui-profiles.png)

### イメージ

| フィールド | 例 | 説明 |
| --- | --- | --- |
| ID | `debian12` | プロファイルから参照する識別子 |
| 表示名 | `Debian 12` | 一覧表示用 |
| パス | `/var/lib/libvirt/images/debian-12.qcow2` | ホスト上の絶対パス。URL 指定時は空欄可 |
| URL | `https://cloud-images.ubuntu.com/.../noble.img` | 指定するとコントローラがダウンロードしてキャッシュ |
| OS ID | `debian12` | osinfo-db の short-id（マシンタイプ・推奨値・virtio デバイスに使用） |
| Arch | `x86_64` | `x86_64` / `aarch64` |
| 追加パッケージ | `git, nodejs, jq` | cloud-init が導入するパッケージ。OS ごとに名前が異なる場合に指定。空欄なら `GAV_CLOUD_INIT_PACKAGES` の既定値 |
| 公式インストーラ | Docker | Docker CE を `download.docker.com` の公式 apt リポジトリから導入 |
| パッケージ導入前 | （任意） | git / nodejs 導入前に root で実行するシェル（apt ミラー等） |
| 追加セットアップ | （任意） | パッケージ導入後に root で実行するシェル |

![イメージ管理](docs/management-ui-images.png)

追加時にコントローラがパスを読み、qcow2 ヘッダを検証します。base image は
content fingerprint 付きの libvirt ボリュームとして一度だけアップロードされます。

`URL` を指定した場合は、コントローラが `GAV_IMAGE_CACHE_DIR`
（既定 `<GAV_STATE_DIR>/images`）へダウンロードし、検証後にそのローカルパスを
カタログへ保存します。同じ URL はキャッシュを再利用します。URL のファイルが
消えた場合は次回 `Prepare` / VM 作成時に再ダウンロードします。
ダウンロードはコントローラ側で行われるため、信頼できる URL のみ登録してください
（上限 20 GiB）。

`追加パッケージ` は OS ごとに名前が異なるライブラリ（`git`・`nodejs`・
ディストリ固有の `-dev` パッケージなど）をイメージ単位で指定するためのものです。
空欄の場合は `GAV_CLOUD_INIT_PACKAGES`（既定 `git,nodejs`）が使われます。
`node.js` / `node-js` は Debian/Ubuntu の `nodejs` に正規化されます。
指定したパッケージは cloud-init の `packages:` として VM 起動時に apt で導入されます。

### Docker をプリインストールする

イメージ編集で **「Docker CE を公式リポジトリからインストールする」** を有効にすると、
cloud-init が Debian/Ubuntu の公式 Docker apt リポジトリを追加し、
`docker-ce`・`docker-ce-cli`・`containerd.io`・`docker-buildx-plugin`・
`docker-compose-plugin` を導入します。非 root ランナーは `docker` グループに追加されます。

追加のツールは「追加セットアップスクリプト」に root 実行のシェルとして書けます。
Docker 公式導入の後、ランナー登録の前に実行されます。信頼できる内容だけを
入力してください。

git / nodejs の導入**前**に処理したい場合（apt ミラー、プロキシ、追加リポジトリの
設定など）は「パッケージ導入前スクリプト」を使います。これは cloud-init の
`bootcmd` として、パッケージ導入モジュールより先に root で実行されます。
（エアギャップ環境ではイメージに同梱し、空欄 + `GAV_CLOUD_INIT_PACKAGES=` にしてください）。

### プロファイル（ラベル設定）

| フィールド | 例 | 説明 |
| --- | --- | --- |
| 名前 | `large` | プロファイルの識別子 |
| Gitea ラベル | `ubuntu-24.04, linux` | カンマ区切り。`ubuntu-24.04` は `ubuntu-24.04:host` に正規化（host モードのみ） |
| イメージ | `debian12` | 使用するイメージ |
| ブリッジ | `br0` | このラベルの VM を接続する Linux ブリッジ。空欄なら `GAV_BRIDGE`（未設定なら `GAV_NETWORK`） |
| DHCP | off | 有効にすると IP を DHCP から取得（IP CIDR/レンジ/ゲートウェイは不要） |
| IP CIDR | `10.20.0.0/24` | 空欄なら `GAV_IP_CIDR`。3 つの IP 設定はセットで指定 |
| IP レンジ | `10.20.0.100-10.20.0.199` | 空欄なら `GAV_IP_RANGE` |
| ゲートウェイ | `10.20.0.1` | 空欄なら `GAV_IP_GATEWAY` |
| DNS | `10.20.0.53` | 空欄ならゲートウェイ / `GAV_IP_DNS` |
| vCPU | `2` | 0 で osinfo 推奨値 |
| メモリ | `4096` | MiB。0 で osinfo 推奨値 |
| ディスク | `40` | GiB。0 で osinfo 推奨値 |
| プールサイズ | `2` | pool モードでは維持台数、on-demand モードでは同時実行の上限（0 は無制限） |

コントローラはプロファイルごとに独立したプールを持ち、`poolSize` 台を維持します。
`ブリッジ` と IP 設定はプロファイルごとに独立して指定できます。IP の 3 項目
（CIDR / レンジ / ゲートウェイ）をすべて空欄にするとグローバル設定を使い、
すべて指定するとそのサブネットから払い出します。`DHCP` を有効にしたプロファイルは
IP を静的に払い出しません。
ラベルを分ければ「小型ラベルは 1 vCPU / 1 GiB」「大型ラベルは 4 vCPU / 8 GiB」の
ように、同じ Gitea インスタンスで複数のランナークラスを運用できます。

### 設定の保持

すべての UI 設定は controller が `<GAV_STATE_DIR>` 配下の **bbolt** に保存し、
再起動後も維持されます。

| ファイル | 内容 |
| --- | --- |
| `<GAV_DB_FILE>`（既定 `<state>/controller.db`） | イメージ、プロファイル、Gitea 連携、モード、最大 VM 数、VM 一覧、待機キュー。**0600** |
| `<GAV_IMAGE_CACHE_DIR>`（既定 `<state>/images`） | URL からダウンロードした qcow2 |

- bbolt の更新はトランザクションで行われ、`run` だけが書き込みます。
- 既存の `catalog.json` / `state.json` がある場合、bbolt が空の初回起動時に
  一度だけインポートします。以降は bbolt が正です。
- Gitea の登録トークン・webhook シークレットは bbolt 内に平文で入るため、
  ファイル権限（0600）とバックアップの管理に注意してください。
- 環境変数は **初期シード** と Gitea 設定のフォールバックです。UI で保存した値が優先されます。
- バックアップは `controller.db` と `images/` を取得するのが簡単です。イメージは URL を
  登録していれば再ダウンロードできます。

### カタログファイル

設定は controller の bbolt データベースに保存されます。以下は論理的なカタログの例です
（旧バージョンの `catalog.json` は初回にインポートされます）。

```json
{
  "version": 1,
  "mode": "on-demand",
  "maxVms": 10,
  "images": [
    {
      "id": "debian12",
      "name": "Debian 12",
      "path": "/var/lib/libvirt/images/debian-12.qcow2",
      "osId": "debian12",
      "arch": "x86_64",
      "packages": ["git", "nodejs", "jq"]
    }
  ],
  "profiles": [
    {
      "name": "large",
      "labels": ["debian-large:host"],
      "imageId": "debian12",
      "bridge": "br0",
      "dhcp": false,
      "ipCidr": "10.20.0.0/24",
      "ipRange": "10.20.0.100-10.20.0.199",
      "ipGateway": "10.20.0.1",
      "ipDns": ["10.20.0.53"],
      "vcpus": 2,
      "memoryMb": 1536,
      "diskGb": 12,
      "poolSize": 1
    }
  ]
}
```

- カタログが無い初回起動時、`GAV_BASE_IMAGE` が設定されていれば
  `GAV_OS_ID` / `GAV_RUNNER_LABELS` / `GAV_MEMORY_MB` / `GAV_VCPUS` / `GAV_DISK_GB` /
  `GAV_POOL_SIZE` から `default` イメージ・プロファイルを作成します。
  `GAV_BASE_IMAGE` が空なら **空のカタログで起動** し、UI から追加できます。
- 一度作成されたら UI/API の設定が優先です（環境変数は初期値のみ）。
- プロファイルを削除しても既存 VM はすぐには消えません。ジョブ終了または
  `GAV_MAX_LIFETIME` で回収され、以降は新規作成されません。
- リソース変更は **新しく作成される VM** に適用されます。既存 VM を新しいサイズに
  したい場合は削除して Reconcile してください。

## 管理 UI（Next.js + Chakra UI）

`gitea-actions-vm serve` は controller に gRPC で接続し、管理用 JSON API と
Next.js 16 の **static export**（`output: "export"`）を配信します。
controller（`gitea-actions-vm run`）は別プロセスで起動してください。
UI は [Chakra UI v3](https://chakra-ui.com/) で作られており、ビルド後は
Node.js 不要で Go バイナリ（+ 静的ファイル）だけで動きます。

![管理 UI](docs/management-ui.png)

![スケジューリング設定](docs/management-ui-settings.png)

### ビルドと起動

```console
$ make ui                       # cd ui && npm ci && npm run build（ui/out を生成）
$ gitea-actions-vm run          # controller（bbolt/gRPC/webhook）
$ gitea-actions-vm serve        # 管理 UI/API（http://127.0.0.1:8080）
```

`serve` は次の環境変数を尊重します。

| 変数 | 既定値 | 説明 |
| --- | --- | --- |
| `GAV_HTTP_ADDR` | `127.0.0.1:8080` | 管理 UI/API の待ち受けアドレス（`--http-addr` で上書き可） |
| `GAV_UI_DIR` | `ui/out` | エクスポート済み UI のディレクトリ（`--ui-dir` で上書き可） |
| `GAV_HTTP_TOKEN` | （空） | 設定すると `/api/v1/*` に Bearer トークンが必要 |
| `GAV_GRPC_ADDR` | `127.0.0.1:9090` | controller の gRPC 待ち受け（`serve` が接続） |
| `GAV_GRPC_TOKEN` | （空） | controller gRPC の共有トークン。`run`/`serve` で同じ値 |
| `GAV_WEBHOOK_ADDR` | `127.0.0.1:8081` | controller の webhook 待ち受け（管理 API とは別ポート） |
| `GAV_WEBHOOK_URL` | 自動 | UI の Webhook URL のフォールバック（UI で変更可） |

UI では以下を操作できます。

- プール設定（ネットワーク / IP レンジ / Gitea / カタログ）の確認
- **イメージの追加・編集・削除**（qcow2 のパス、OS ID、OS ごとの追加パッケージ）
- **ラベル設定（プロファイル）の追加・編集・削除**
  （ラベル、イメージ、ブリッジ、DHCP / IP レンジ、vCPU、メモリ、ディスク、プールサイズ）
- プロファイルを選んで「VM を作成」、VM の「削除」
- 管理下 VM の一覧（プロファイル・**ジョブ ID / リポジトリ**・ラベル・
  リソース・状態・IP・経過時間）を 5 秒ごとに自動更新
- **待機キュー**（順番・ジョブ・ラベル・待機時間）の表示
- スケジューリング設定（`on-demand` / `pool`、最大 VM 数）
- **Gitea 連携設定**（URL、登録トークン、webhook シークレット、Webhook URL の編集）
- 「Reconcile」でプールを即時補充（オンデマンドでは保留ジョブの処理）
- `GAV_HTTP_TOKEN` 設定時のトークン入力（ブラウザの localStorage に保存）

### API

| メソッド | パス | 説明 |
| --- | --- | --- |
| `GET` | `/api/v1/health` | ヘルスチェック（認証不要） |
| `GET` | `/api/v1/settings` | スケジューリング設定（mode / maxVms） |
| `PUT` | `/api/v1/settings` | スケジューリング設定を変更 |
| `GET` | `/api/v1/gitea` | Gitea 連携設定（シークレットは返さない） |
| `PUT` | `/api/v1/gitea` | Gitea URL・登録トークン・webhook シークレットを変更 |
| `GET` | `/api/v1/overview` | プール設定・稼働状況 |
| `GET` | `/api/v1/instances` | 管理下 VM の一覧（libvirt の現在状態つき） |
| `GET` | `/api/v1/queue` | 待機中のジョブ（順番・待機時間） |
| `POST` | `/api/v1/instances` | VM を 1 台作成（body: `{"profile":"small"}`、省略時は先頭プロファイル） |
| `DELETE` | `/api/v1/instances/{name}` | VM を削除（ドメイン + ボリューム） |
| `POST` | `/api/v1/reconcile` | Reconcile を実行 |
| `GET` | `/api/v1/images` | イメージ一覧 |
| `POST` | `/api/v1/images` | イメージを追加／更新（upsert） |
| `DELETE` | `/api/v1/images/{id}` | イメージを削除（使用中は 409） |
| `GET` | `/api/v1/profiles` | ラベル設定一覧 |
| `POST` | `/api/v1/profiles` | ラベル設定を追加／更新（upsert） |
| `DELETE` | `/api/v1/profiles/{name}` | ラベル設定を削除 |

`GAV_HTTP_TOKEN` を設定した場合、`Authorization: Bearer <token>` または
`X-GAV-Token: <token>` が必要です（`/api/v1/health` を除く）。

```console
$ curl -H "Authorization: Bearer $GAV_HTTP_TOKEN" \
    http://127.0.0.1:8080/api/v1/instances
```

### 開発

```console
$ cd ui
$ NEXT_PUBLIC_API_BASE=http://127.0.0.1:8080 npm run dev   # http://localhost:3000
```

API は CORS を許可しているため、Next.js の dev サーバから直接叩けます。
本番は `npm run build` の静的成果物を Go サーバが同一オリジンで配信します。

> **セキュリティ**: 既定では `127.0.0.1` にのみバインドしますが、API は VM を
> 作成・削除できるため、外部公開する場合は `GAV_HTTP_TOKEN` と TLS 終端
> （リバースプロキシ）を必ず併用してください。リモートから使う場合は
> `ssh -L 8080:127.0.0.1:8080 host` のような SSH トンネルが簡単です。

## systemd で常駐

controller と Web は別ユニットです。

- `deploy/gitea-actions-vm.service`: controller（bbolt / gRPC / webhook）
- `deploy/gitea-actions-vm-web.service`: 管理 API/UI

```bash
sudo useradd --system --home /var/lib/gitea-actions-vm --create-home gitea-actions-vm
sudo usermod -aG libvirt gitea-actions-vm
sudo install -d -m 0755 /etc/gitea-actions-vm
sudo install -m 0600 /dev/null /etc/gitea-actions-vm/env
sudoedit /etc/gitea-actions-vm/env          # GAV_* と GAV_GRPC_TOKEN を書く
sudo install -m 0644 deploy/gitea-actions-vm.service /etc/systemd/system/
sudo install -m 0644 deploy/gitea-actions-vm-web.service /etc/systemd/system/
sudo install -m 0755 bin/gitea-actions-vm /usr/local/bin/
sudo systemctl daemon-reload
sudo systemctl enable --now gitea-actions-vm gitea-actions-vm-web
```

UI を配置する場合:

```console
$ sudo install -d /usr/share/gitea-actions-vm/ui
$ sudo cp -r ui/out/. /usr/share/gitea-actions-vm/ui/
```

`gitea-actions-vm-web.service` は `GAV_GRPC_ADDR` / `GAV_GRPC_TOKEN` で
controller に接続します。`controller.db` は controller だけが開きます。

`/etc/gitea-actions-vm/env` の例は [.env.example](.env.example) を参照してください。

## セキュリティ上の注意

- ランナーはゲスト内で **host モード** 実行です。VM 境界が分離単位であり、
  VM 内のプロセス間分離はありません。
- `GAV_RUNNER_SUDO=true`（既定）ではジョブが VM 内で root 相当の操作を
  できます。信頼できないリポジトリを実行する場合は `GAV_RUNNER_SUDO=false`
  にしてください。
- ランナープロセス自体を root で動かす場合は `GAV_RUNNER_USER=root` を指定します。
  この場合 cloud-init は追加ユーザーを作らず、既存の root と `/root` を使います。
  ジョブが最初から root を前提とする場合以外は、既定の `runner` + sudo の方が
  権限を落とせるため扱いやすいです。root 指定時は root の SSH 鍵は設定されません
  （コンソール接続は可能）。
- 登録トークンは cloud-init の user-data（root 専用 0700 のブートストラップ
  スクリプト）に埋め込まれ、seed ISO はゲストの root から読めます。
  ジョブは通常 `runner` ユーザーで動きますが、sudo 有効時は登録トークンに
  到達可能です。**最小権限の登録トークン（リポジトリ／組織スコープ）を使い、
  必要に応じてローテーションしてください。** ジョブ割り当て時に ephemeral
  ランナーの資格情報自体は失効します。
- `GAV_SSH_KEY_FILE` / `GAV_SSH_AUTHORIZED_KEYS` は任意です。指定しない場合、
  VM へのログインは `virsh console` のみになります。
- controller の bbolt（`controller.db`）は 0600 で保存されます。
- controller gRPC は既定で loopback です。`GAV_GRPC_TOKEN` を `run`/`serve` で
  共有し、リモート配置する場合は TLS 終端を前段に置いてください。

## トラブルシューティング

1. `gitea-actions-vm doctor` で libvirt・ストレージプール・osinfo-db・
   ベースイメージ・IP プール・ブリッジ／ネットワークを確認。
   `doctor` は `controller.db` を開くため、controller を停止してから実行します。
2. VM のコンソールを見る:
   ```console
   $ virsh console gav-xxxxxxxx      # 抜けるには Ctrl-]
   ```
3. `gav list` で状態と IP を確認。`gav create --wait` は SSH ポートが開くまで待ちます。
4. ゲスト内の cloud-init ログ（SSH できる場合）:
   ```console
   $ ssh runner@192.0.2.10 'sudo journalctl -u cloud-init --no-pager'
   $ ssh runner@192.0.2.10 'cat /var/log/cloud-init-output.log'
   ```
5. ランナーが Gitea に現れない場合:
   - ゲストから `GAV_GITEA_URL` と `dl.gitea.com` に到達できるか
   - プロファイルのラベルが `runs-on` と一致しているか
   - 登録トークンのスコープ（インスタンス／組織／リポジトリ）
   - `gav render --only seed` で user-data を確認

## 制限事項

- 1 台の VM は 1 ジョブのみ（ephemeral）。並列実行数は最大 VM 数
  （UI / `GAV_MAX_VMS`）とプロファイルの同時実行上限で決まります。
- ランナーは Docker コンテナではなく VM 内の host モードで動作します。
  Docker が必要なジョブは、イメージ設定の「Docker CE（公式リポジトリ）」を
  有効にするか、追加セットアップスクリプトで導入してください。
- 静的 IP は IPv4 のみ。UEFI は使用せず BIOS で起動します。
- コントローラは単一プロセス前提です（複数同時起動は想定していません）。
- `GAV_STATE_DIR` を削除すると既存 VM の管理情報が失われ、管理外の VM として
  残ります（`virsh list` で確認し、手動で削除してください）。
- アイドル状態のまま `GAV_MAX_LIFETIME` を超えた VM は登録解除されずに
  回収されるため、Gitea 側にオフラインのランナーが残ることがあります。

## 開発

```
cmd/gitea-actions-vm/   CLI（run / serve / create / list / destroy / render / doctor）
internal/api/           管理 API と静的 UI の配信
internal/catalog/       イメージ／プロファイル（カタログ）の保存と検証
ui/                     Next.js + Chakra UI（static export）の管理画面
internal/config/        環境変数の読み込みと検証
internal/ipam/          IPv4 レンジ、除外、MAC 導出
internal/cloudinit/     meta-data / user-data / network-config の生成
internal/seed/          go-diskfs による cidata ISO9660 の生成
internal/storage/       libvirt ストレージプール／ボリューム操作、qcow2 ヘッダ解析
internal/vm/            osinfo-go + libvirtxml によるドメイン XML と libvirt 操作
internal/pool/          状態管理、VM の作成・回収・補充
internal/osdb/          osinfo-db の探索
```

```console
$ make test
$ make vet
$ GOOS=linux go build ./...
```

### 実 Gitea での検証

Debian 12 cloud image + libvirt 10.0.0 + **Gitea 28.4.0** + **gitea-runner 5.2.0**
で以下を確認済みです。

- `push` で workflow が起動し、ゲストの ephemeral ランナーが登録される
- ジョブは VM 内で実行される（`GAV_HOSTNAME` = ドメイン名、`GAV_IP` =
  `GAV_IP_RANGE` のアドレス、`GAV_USER` = `runner`）
- `actions/checkout@v4` が VM 内で成功する（`git` と `nodejs` は cloud-init が導入）
- ジョブ終了後にゲストが poweroff し、コントローラがドメインとボリュームを削除して
  代替 VM を作成する
- 2 本目のジョブは新しい VM（新しいランナー）で実行され、同じサイクルを繰り返す
- **オンデマンドモード**（`GAV_MAX_VMS=1`）で、ジョブ queued 前は VM 0 台、
  queued 後に 1 台だけ作成され、完了 webhook で削除されること
- 2 ジョブを push した場合、1 台ずつ順番に実行され（最大同時 1 台）、
  ジョブ 7 → VM `gav-fa4dd4ce`、ジョブ 8 → VM `gav-0bf9193c` と別 VM になり、
  両方 success・最終的に VM 0 台になること
- 3 ジョブ・`GAV_MAX_VMS=1` で、1 台実行 + 2 台待機（キュー）になること
- 待機中にコントローラを再起動してもキューが保持され、再起動後も
  ジョブ 1/2/3 がそれぞれ別 VM で success、最終的に VM 0 台・キュー 0 になること

管理 UI についても、ビルドした static export を Go サーバから配信し、
ヘッドレス Chromium で以下を確認済みです。

- ダッシュボードの表示（設定カード・VM 一覧・自動更新）
- UI からの **イメージ追加**（qcow2 パス + OS ID）
- UI からの **ラベル設定追加**（`debian-small` 1 vCPU / 1024 MiB / 10 GiB、
  `debian-large` 2 vCPU / 1536 MiB / 12 GiB、それぞれ poolSize 1）
- プロファイルごとに VM が 2 台作成され、libvirt の XML とボリューム容量が
  指定どおり（1 vCPU / 1 GiB / 10 GiB、2 vCPU / 1.5 GiB / 12 GiB）になること
- イメージの「追加パッケージ」に `git, nodejs, jq` を指定し、VM 内で `jq` が
  導入されていること（cloud-init の `packages:`）
- `gav render --profile small` の cloud-init に
  `--labels 'debian-small:host'` が入ること
- UI からの VM 削除、`GAV_HTTP_TOKEN` 設定時のトークン入力モーダル

再現手順は「クイックスタート」のとおりです。Gitea 側でリポジトリ用の
登録トークンを発行し、管理 UI の「ラベル設定」で `runs-on` と同じラベルを持つ
プロファイル（イメージ・vCPU・メモリ・ディスク・プールサイズ）を作成してください。
