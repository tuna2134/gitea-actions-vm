# gitea-actions-vm

Gitea Actions のジョブを **1 ジョブ = 1 台の使い捨て VM** で実行するための、
libvirt ベースのランナー VM コントローラです。

- [osinfo-go](https://github.com/tuna2134/osinfo-go) で osinfo-db から OS プロファイル
  （マシンタイプ・CPU・推奨メモリ/ディスク・virtio デバイスなど）を解決し、
- [libvirt.org/go/libvirt](https://pkg.go.dev/libvirt.org/go/libvirt) で
  ストレージプール／ボリューム／ドメインを作成・起動・削除し、
- [libvirt.org/libvirt-go-xml](https://pkg.go.dev/libvirt.org/libvirt-go-xml) で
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

- **1 ジョブ 1 VM**。VM はジョブ終了後にゲスト自身が poweroff し、
  コントローラがドメインとボリュームを削除して次の VM を作ります。
- **ephemeral runner**（`register --ephemeral`）を使うため、1 台の VM は
  1 ジョブしか受信しません。ジョブ割り当て時にランナー資格情報は失効します。
- **IP アドレス割り当てとブリッジを環境変数で指定**できます
  （`GAV_BRIDGE` / `GAV_NETWORK`、`GAV_IP_CIDR` / `GAV_IP_RANGE` /
  `GAV_IP_GATEWAY` / `GAV_IP_DNS` / `GAV_IP_EXCLUDE`）。
- ストレージはすべて libvirt 管理:
  base image は volume としてアップロードし、VM ごとのディスクは
  backing store 付き qcow2 volume を `StorageVol.Resize` で拡張、
  cloud-init seed も ISO volume としてアップロード。
- 状態は JSON に永続化され、コントローラ再起動時は既存 VM を引き継ぎます
  （ジョブ実行中の VM を勝手に消しません）。
- `render` で libvirt に触れずに生成物を確認、`doctor` で環境を診断できます。

## 必要なもの

ホスト:

- Linux + libvirt（`qemu:///system`）と QEMU/KVM
- libvirt のストレージプールを作成・起動できる権限（通常は `libvirt` グループ）
- `osinfo-db`（`apt install osinfo-db` / `dnf install osinfo-db`、
  または osinfo-db の git checkout を `GAV_OSINFO_DB` で指定）
- qcow2 の cloud image（Ubuntu / Debian など）
- Go 1.22 以上（ビルドする場合）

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

## クイックスタート（ブリッジ）

既存のホストブリッジ（例: `br0`）に VM を接続し、`br0` のセグメントから
静的 IP を割り当てる例です。

```bash
# cloud image を用意
sudo curl -fL -o /var/lib/libvirt/images/noble-server-cloudimg-amd64.img \
  https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img

export GAV_BRIDGE=br0
export GAV_IP_CIDR=10.20.0.0/24
export GAV_IP_RANGE=10.20.0.100-10.20.0.199
export GAV_IP_GATEWAY=10.20.0.1
export GAV_IP_DNS=10.20.0.1
export GAV_BASE_IMAGE=/var/lib/libvirt/images/noble-server-cloudimg-amd64.img
export GAV_OS_ID=ubuntu24.04
export GAV_POOL_SIZE=2

export GAV_GITEA_URL=https://gitea.example.com
export GAV_RUNNER_REGISTRATION_TOKEN='<Gitea の登録トークン>'
export GAV_RUNNER_LABELS='ubuntu-24.04:host,ubuntu-latest:host'
export GAV_SSH_KEY_FILE="$HOME/.ssh/id_ed25519.pub"   # 任意（デバッグ用）

gitea-actions-vm doctor     # 環境チェック
gitea-actions-vm run        # 常駐（Ctrl-C で停止。VM は残ります）
```

ワークフロー側:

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

`runs-on` は `GAV_RUNNER_LABELS` のいずれかと一致させてください。
ジョブは VM 内で **host モード**（`ubuntu-24.04:host`）で実行されます。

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

## クイックスタート（libvirt ネットワーク）

ホストブリッジを用意したくない場合は、libvirt の NAT ネットワークを使えます。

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

gitea-actions-vm doctor
gitea-actions-vm run
```

> **注意**: `default` ネットワークの DHCP 範囲（既定 `192.168.122.2-254`）と
> `GAV_IP_RANGE` が重なると、同じ IP が DHCP で他の VM に割り当てられる可能性が
> あります。`virsh net-edit default` で DHCP 範囲を狭めるか、`GAV_IP_RANGE` を
> DHCP 範囲外にしてください（ブリッジ利用時は DHCP サーバの有無に合わせてください）。

## 動作の流れ

1. `gitea-actions-vm run` は `GAV_POOL_SIZE` 台の VM を維持します。
2. VM 作成時:
   1. base image を content fingerprint 付きの名前で libvirt volume にアップロード
      （同じイメージなら 2 回目以降は再利用）。
   2. VM 用 qcow2 volume を作成し、base を backing store に指定。
      さらに `StorageVol.Resize` で `GAV_DISK_GB`（未指定なら osinfo の推奨値）
      まで拡張。
   3. `GAV_IP_RANGE` から空き IP を確保し、IP から決定的に MAC を生成。
   4. cloud-init の `meta-data` / `network-config` / `user-data` を YAML で生成し、
      go-diskfs で `cidata` ラベルの ISO9660 を作成して volume にアップロード。
   5. osinfo-go でドメイン XML を生成し、libvirt で define → start。
3. ゲスト:
   - cloud-init が `eth0` に静的 IP・デフォルトルート・DNS を設定。
   - gitea-runner をダウンロード（既にイメージ内にあればそれを使用）し、
     `register --no-interactive --ephemeral` で登録、`daemon` を起動。
   - 1 ジョブを実行して daemon が終了したら、ゲストが poweroff。
4. ホスト:
   - ドメインが `shutoff` / `crashed` になったら、ACPI shutdown（必要なら強制）→
     undefine → seed/root volume 削除 → 状態から削除。
   - 足りない台数だけ新しい VM を作成。
   - `GAV_MAX_LIFETIME` を超えた VM はジョブの有無に関わらず回収。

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

`GAV_` 接頭辞の環境変数で設定します。すべて任意ですが、
`GAV_BASE_IMAGE`・`GAV_IP_CIDR`・`GAV_IP_RANGE`・`GAV_IP_GATEWAY` は必須です。

### libvirt / ストレージ

| 変数 | 既定値 | 説明 |
| --- | --- | --- |
| `GAV_LIBVIRT_URI` | `qemu:///system` | libvirt 接続 URI |
| `GAV_STATE_DIR` | `/var/lib/gitea-actions-vm` | 状態 JSON の保存先（サービスユーザーが書き込み可能であること） |
| `GAV_STORAGE_POOL` | `gitea-actions-vm` | 使用する libvirt ストレージプール名。無ければ dir プールとして作成 |
| `GAV_STORAGE_DIR` | `/var/lib/libvirt/images/gitea-actions-vm` | プールのターゲットディレクトリ |
| `GAV_DOMAIN_PREFIX` | `gav` | ドメイン名の接頭辞（`gav-xxxxxxxx`） |
| `GAV_DOMAIN_TYPE` | `kvm` | `kvm` または `qemu` |
| `GAV_BASE_IMAGE` | （必須） | ローカルの qcow2 cloud image パス |
| `GAV_OSINFO_DB` | 自動検出 | osinfo-db のディレクトリ（`/usr/share/osinfo` など） |
| `GAV_OS_ID` | `ubuntu24.04` | osinfo の short-id（例: `debian12`, `ubuntu22.04`） |
| `GAV_ARCH` | ホスト | ゲストアーキテクチャ（`amd64` / `arm64` など） |
| `GAV_MEMORY_MB` | osinfo 推奨 | メモリ（MiB） |
| `GAV_VCPUS` | osinfo 推奨 | vCPU 数 |
| `GAV_DISK_GB` | osinfo 推奨 | ルートディスク容量（GiB） |

### ネットワーク / IP 割り当て

| 変数 | 既定値 | 説明 |
| --- | --- | --- |
| `GAV_BRIDGE` | （空） | 接続するホストブリッジ。指定時は `GAV_NETWORK` より優先 |
| `GAV_NETWORK` | `default` | `GAV_BRIDGE` が空のときに使う libvirt ネットワーク名 |
| `GAV_IP_CIDR` | （必須） | VM が属する IPv4 サブネット（例 `10.20.0.0/24`） |
| `GAV_IP_RANGE` | （必須） | 割り当てる IP の範囲（`10.20.0.100-10.20.0.199`、または CIDR） |
| `GAV_IP_GATEWAY` | （必須） | デフォルトゲートウェイ |
| `GAV_IP_DNS` | ゲートウェイ | DNS サーバ（カンマ区切り） |
| `GAV_IP_EXCLUDE` | （空） | 割り当て禁止 IP（カンマ区切り） |
| `GAV_MAC_PREFIX` | `52:54:00` | MAC の先頭 3 オクテット |
| `GAV_NIC_MODEL` | osinfo 依存 | NIC モデル（通常 `virtio`） |
| `GAV_MTU` | 0（既定） | ゲスト NIC の MTU |

IP は cloud-init の network-config v2 で **静的設定**されます。
MAC は `GAV_MAC_PREFIX` + IP の下位 3 オクテット（例 `10.20.0.100` →
`52:54:00:00:00:64`）で、同じ IP には常に同じ MAC が付きます。
IPv4 のみ対応しています。

### プール制御

| 変数 | 既定値 | 説明 |
| --- | --- | --- |
| `GAV_POOL_SIZE` | `1` | 維持する VM 台数（0 で自動作成なし） |
| `GAV_RECONCILE_INTERVAL` | `5s` | 監視・補充の間隔 |
| `GAV_MAX_LIFETIME` | `6h` | VM の最大寿命。超えたらジョブ中でも回収 |
| `GAV_SHUTDOWN_GRACE` | `60s` | 削除時の ACPI shutdown 待ち時間 |

### Gitea ランナー

| 変数 | 既定値 | 説明 |
| --- | --- | --- |
| `GAV_GITEA_URL` | （空） | Gitea の URL。設定すると VM 内でランナーを起動 |
| `GAV_RUNNER_REGISTRATION_TOKEN` | （空） | 登録トークン。`GITEA_RUNNER_REGISTRATION_TOKEN` も可 |
| `GAV_RUNNER_LABELS` | （空） | ラベル（カンマ区切り）。runner 利用時は必須。例 `ubuntu-24.04:host` |
| `GAV_RUNNER_VERSION` | `5.2.0` | gitea-runner のバージョン（ダウンロード URL に使用） |
| `GAV_RUNNER_DOWNLOAD_URL` | 自動生成 | バイナリの URL を明示指定 |
| `GAV_RUNNER_SHA256` | （空） | ダウンロードしたバイナリの SHA-256（検証する場合） |
| `GAV_RUNNER_BINARY` | `gitea-runner` | ゲスト内の実行ファイル名 |
| `GAV_RUNNER_INSTALL_DIR` | `/usr/local/bin` | インストール先 |
| `GAV_RUNNER_USER` | `runner` | ジョブを実行するユーザー |
| `GAV_RUNNER_WORK_DIR` | `/var/lib/gitea-runner` | ランナーのホーム／作業ディレクトリ |
| `GAV_RUNNER_TIMEOUT` | `3h` | ランナーの 1 ジョブタイムアウト |
| `GAV_RUNNER_EPHEMERAL` | `true` | `register --ephemeral` を付ける |
| `GAV_RUNNER_SUDO` | `true` | `runner` に NOPASSWD sudo を付与 |
| `GAV_RUNNER_INSECURE` | `false` | Gitea の TLS 検証をスキップ |
| `GAV_RUNNER_DISABLE_CACHE` | `true` | ランナーのキャッシュサーバを無効化 |
| `GAV_RUNNER_EXTRA_ARGS` | （空） | `daemon` に追加する引数 |
| `GAV_CLOUD_INIT_PACKAGES` | `git,nodejs` | cloud-init が apt で導入するパッケージ（空文字で無効） |
| `GAV_CLOUD_INIT_PACKAGE_UPDATE` | `true` | パッケージ導入前に `apt-get update` するか |

### その他

| 変数 | 既定値 | 説明 |
| --- | --- | --- |
| `GAV_SSH_KEY_FILE` | （空） | `runner` ユーザーに登録する公開鍵ファイル |
| `GAV_SSH_AUTHORIZED_KEYS` | （空） | 公開鍵を直接指定（カンマ区切り） |
| `GAV_JOB_SCRIPT` | （空） | Gitea の代わりに VM 内で実行するスクリプト（テスト用。実行後に poweroff） |
| `GAV_DEBUG_HOLD` | `false` | ブートストラップ終了後も VM を止めずに保持（`/var/log/gav-bootstrap.log` の調査用） |
| `GAV_LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |

`GAV_JOB_SCRIPT` を指定すると、ランナー登録は行わずにそのスクリプトを
`runner` ユーザーで実行し、終了後に poweroff します。統合テストや
単発の動作確認に便利です。

## コマンド

```console
$ gitea-actions-vm run              # プールを維持（常駐）
$ gitea-actions-vm run --once       # 1 回だけ reconcile して終了（VM は残る）
$ gitea-actions-vm create --wait    # 1 台作成し、SSH が開くまで待つ
$ gitea-actions-vm list             # 管理下の VM 一覧（--json も可）
$ gitea-actions-vm destroy <name>   # 1 台削除（--all で全台）
$ gitea-actions-vm render           # libvirt に触れず XML/cloud-init を表示
$ gitea-actions-vm doctor           # 環境診断
$ gitea-actions-vm env              # 実効設定（トークンはマスク）
```

`render` は `--only domain` / `--only seed`、`--show-secrets` をサポートします。
生成物の確認や、Issue 報告時の添付に使えます。

## systemd で常駐

`deploy/gitea-actions-vm.service` を参照してください。

```bash
sudo useradd --system --home /var/lib/gitea-actions-vm --create-home gitea-actions-vm
sudo usermod -aG libvirt gitea-actions-vm
sudo install -d -m 0755 /etc/gitea-actions-vm
sudo install -m 0600 /dev/null /etc/gitea-actions-vm/env
sudoedit /etc/gitea-actions-vm/env          # GAV_* を書く（登録トークンを含むので 0600）
sudo install -m 0644 deploy/gitea-actions-vm.service /etc/systemd/system/
sudo install -m 0755 bin/gitea-actions-vm /usr/local/bin/
sudo systemctl daemon-reload
sudo systemctl enable --now gitea-actions-vm
```

`/etc/gitea-actions-vm/env` の例は `.env.example` を参照してください。

## セキュリティ上の注意

- ランナーはゲスト内で **host モード** 実行です。VM 境界が分離単位であり、
  VM 内のプロセス間分離はありません。
- `GAV_RUNNER_SUDO=true`（既定）ではジョブが VM 内で root 相当の操作を
  できます。信頼できないリポジトリを実行する場合は `GAV_RUNNER_SUDO=false`
  にしてください。
- 登録トークンは cloud-init の user-data（root 専用 0700 のブートストラップ
  スクリプト）に埋め込まれ、seed ISO はゲストの root から読めます。
  ジョブは通常 `runner` ユーザーで動きますが、sudo 有効時は登録トークンに
  到達可能です。**最小権限の登録トークン（リポジトリ／組織スコープ）を使い、
  必要に応じてローテーションしてください。** ジョブ割り当て時に ephemeral
  ランナーの資格情報自体は失効します。
- `GAV_SSH_KEY_FILE` / `GAV_SSH_AUTHORIZED_KEYS` は任意です。指定しない場合、
  VM へのログインは `virsh console` のみになります。
- 状態ファイル（`state.json`）は 0600 で保存されます。登録トークンは含みません。

## トラブルシューティング

1. `gitea-actions-vm doctor` で libvirt・ストレージプール・osinfo-db・
   ベースイメージ・IP プール・ブリッジ／ネットワークを確認。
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
   - `GAV_RUNNER_LABELS` が `runs-on` と一致しているか
   - 登録トークンのスコープ（インスタンス／組織／リポジトリ）
   - `gav render --only seed` で user-data を確認

## 制限事項

- 1 台の VM は 1 ジョブのみ（ephemeral）。並列実行数は `GAV_POOL_SIZE` で決まります。
- ランナーは Docker コンテナではなく VM 内の host モードで動作します。
  Docker が必要なジョブは、あらかじめイメージ内に Docker を入れてください。
- 静的 IP は IPv4 のみ。UEFI は使用せず BIOS で起動します。
- コントローラは単一プロセス前提です（複数同時起動は想定していません）。
- `GAV_STATE_DIR` を削除すると既存 VM の管理情報が失われ、管理外の VM として
  残ります（`virsh list` で確認し、手動で削除してください）。
- アイドル状態のまま `GAV_MAX_LIFETIME` を超えた VM は登録解除されずに
  回収されるため、Gitea 側にオフラインのランナーが残ることがあります。

## 開発

```
cmd/gitea-actions-vm/   CLI（run / create / list / destroy / render / doctor）
internal/config/        環境変数の読み込みと検証
internal/ipam/          IPv4 レンジ、除外、MAC 導出
internal/cloudinit/     meta-data / user-data / network-config の生成
internal/seed/          go-diskfs による cidata ISO9660 の生成
internal/storage/       libvirt ストレージプール／ボリューム操作、qcow2 ヘッダ解析
internal/vm/            osinfo-go + libvirt-go-xml によるドメイン XML と libvirt 操作
internal/pool/          状態管理、VM の作成・回収・補充
internal/osdb/          osinfo-db の探索
third_party/osinfo-go/  上流の go.mod の module path が `osinfo-go` のため vendored
```

```console
$ make test
$ make vet
$ GOOS=linux go build ./...
```

`third_party/osinfo-go/VENDOR.md` に、vendor した理由と変更点を記載しています。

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

再現手順は「クイックスタート」のとおりです。Gitea 側でリポジトリ用の
登録トークンを発行し、`.gitea/workflows/*.yml` の `runs-on` を
`GAV_RUNNER_LABELS` に合わせてください。
