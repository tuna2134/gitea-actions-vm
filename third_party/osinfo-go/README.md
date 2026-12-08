# osinfo-go

[libosinfo](https://libosinfo.org/) の osinfo-db を読み、libvirt のドメイン XML を生成する Go ライブラリと CLI です。

- osinfo-db の XML をそのまま入力にします（インストール済みの `/usr/share/osinfo` でも、osinfo-db の git チェックアウトでも可）
- libosinfo と同じ継承ルールで OS 定義を解決します（`derives-from` / `clones` を辿り、`resources inherit="true"`、`devices` / `firmware` の `supported="false"` による無効化と再有効化に対応）
- OS ごとの推奨リソース、ファームウェア（BIOS/EFI）、チップセット、対応デバイス（virtio-net、virtio-blk、qxl、ich9、xhci、virtio-rng、virtio-balloon など）からドメイン XML を組み立てます
- XML の型定義には公式の [`libvirt.org/libvirt-go-xml`](https://pkg.go.dev/libvirt.org/libvirt-go-xml) を使用しています
- 生成した XML は libvirt 公式の RNG スキーマ（`virt-xml-validate`）で検証するテストを同梱しています
- VPS 管理プログラム向けに、インスタンスごとの名前 / UUID / MAC / ディスク / ネットワーク指定、`embed.FS` からの DB 読み込み、`DomainDefineXML` にそのまま渡せる XML 出力に対応しています

## 必要環境

- Go 1.22 以上
- osinfo-db（`/usr/share/osinfo` など）
  - Fedora / RHEL 系: `sudo dnf install osinfo-db`
  - Debian / Ubuntu 系: `sudo apt install osinfo-db`
  - 手元のチェックアウトを使う場合: `git clone https://gitlab.com/libosinfo/osinfo-db.git`
- 生成した XML の検証まで行う場合のみ: libvirt（`virt-xml-validate`）

## ビルドとインストール

```console
$ make build                     # bin/osinfo-domain
$ go install ./cmd/osinfo-domain  # $GOBIN に入れる場合
```

## CLI の使い方

osinfo-db の場所は `--osinfo-db` で指定します。省略時は `$OSINFO_DB_DIR`、`/usr/share/osinfo`、`/usr/local/share/osinfo`、`~/.local/share/osinfo` の順に探します。

### OS 一覧

```console
$ osinfo-domain list --search fedora34
SHORT-ID  NAME       FAMILY  ARCHES
fedora34  Fedora 34  linux   aarch64,armv7l,i686,x86_64
```

### OS の詳細（解決後のリソース・デバイス）

```console
$ osinfo-domain show fedora34
id:        http://fedoraproject.org/fedora/34
short-id:  fedora34
name:      Fedora 34
version:   34
family:    linux
distro:    fedora
vendor:    Fedora Project
released:  2021-04-27
eol:       2022-06-07
arches:    x86_64, aarch64, armv7l, i686
parents:   http://fedoraproject.org/fedora/33
firmware:  x86_64: bios, efi; aarch64: bios; armv7l: bios; i686: bios, efi

resources:
  x86_64    minimum         1 vCPU, 1 GiB RAM, 10 GiB disk
  x86_64    recommended     2 GiB RAM, 20 GiB disk
  ...

devices (28):
  qxl                         video
  virtio-net                  net
  ...
```

`show` は継承を解決した後の値（親 OS から引き継いだリソース・デバイスを含む）を表示します。

### ドメイン XML の生成

```console
$ osinfo-domain generate fedora34 \
    --name web \
    --memory 4096 \
    --vcpus 2 \
    --cdrom /var/lib/libvirt/images/Fedora-Workstation-34-x86_64-34-1.2.iso \
    -o fedora34.xml
# machine: q35 (advertised by osinfo)
# vcpus: 2 (osinfo recommended resources)
# disk: 20 GiB (osinfo recommended resources)

$ virsh define fedora34.xml
```

`generate` は決定内容を `# ...` のコメントとして **stderr** に出力し、XML は **stdout**（`-o` 指定時はファイル）に出力します。

生成される XML の例:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<domain type="kvm">
  <name>web</name>
  <uuid>…</uuid>
  <title>Fedora 34</title>
  <metadata><libosinfo:libosinfo xmlns:libosinfo="http://libosinfo.org/xmlns/libvirt/domain/1.0"><libosinfo:os id="http://fedoraproject.org/fedora/34"/></libosinfo:libosinfo></metadata>
  <memory unit="MiB">4096</memory>
  <currentMemory unit="MiB">4096</currentMemory>
  <vcpu placement="static">2</vcpu>
  <os>
    <type arch="x86_64" machine="q35">hvm</type>
    <boot dev="cdrom"/>
    <boot dev="hd"/>
  </os>
  <features>
    <acpi/>
    <apic/>
  </features>
  <cpu mode="host-passthrough"/>
  <clock offset="utc">…</clock>
  <devices>
    <disk type="file" device="disk">
      <driver name="qemu" type="qcow2" discard="unmap"/>
      <source file="/var/lib/libvirt/images/web.qcow2"/>
      <target dev="vda" bus="virtio"/>
    </disk>
    …
  </devices>
</domain>
```

`<metadata>` に osinfo の OS ID を埋め込むため、virt-install などの libosinfo 連携ツールと同じようにゲストを識別できます。

### 主なオプション

| オプション | 説明 |
| --- | --- |
| `--name NAME` | ドメイン名（既定: OS の short-id） |
| `--domain-type TYPE` | `<domain type="...">`（既定: `kvm`） |
| `--uuid UUID` | UUID（既定: ランダムな v4） |
| `--mac ADDRESS` | プライマリ NIC の MAC（既定: UUID から決定的に導出） |
| `--arch ARCH` | ゲストのアーキテクチャ（既定: 対応していれば x86_64） |
| `--cpu MODEL` | `host-passthrough`（既定）/ `host-model` / `maximum` / モデル名（`mode="custom"` で出力） |
| `--machine TYPE` | マシンタイプ（既定: osinfo の q35 広告、x86 は pc、それ以外は virt/pseries/s390-ccw-virtio） |
| `--firmware MODE` | `auto` / `bios` / `efi` |
| `--secure-boot MODE` | `auto` / `on` / `off`（Windows 11 は auto で有効） |
| `--tpm MODE` | `auto` / `on` / `off`（Windows 11 は auto で TPM 2.0 を追加） |
| `--memory MiB` | メモリ（MiB） |
| `--vcpus N` | vCPU 数 |
| `--disk PATH` | システムディスクのパス（既定: `/var/lib/libvirt/images/<name>.qcow2`） |
| `--disk-size GiB` | ディスクサイズ（GiB） |
| `--disk-format FORMAT` | `qcow2` / `raw` など（既定: 拡張子から推定） |
| `--cdrom PATH\|URL` | インストールメディア（指定時は CD-ROM を追加し、起動順を cdrom → hd に） |
| `--network NAME` | libvirt ネットワーク名（既定: `default`） |
| `--bridge NAME` | ブリッジ接続（`--network` より優先） |
| `--nic SPEC` | NIC（繰り返し可）。`network=`, `bridge=`, `portgroup=`, `model=`, `mac=`, `mtu=`, `vlan=`, `target=`, `link=`, `queues=` |
| `--model MODEL` | NIC モデルの上書き |
| `--video MODEL` | ビデオモデルの上書き（`none` も可） |
| `--graphics TYPE` | `auto` / `spice` / `vnc` / `none` |
| `--sound MODEL` | `auto` / `none` / `ich9` / `ac97` など |
| `--emulator PATH` | QEMU バイナリのパス |
| `--no-virtio` | virtio デバイスを使わない（SATA/IDE + e1000 系へ） |
| `-o, --output FILE` | XML の出力先 |

## ネットワーク設定

### 単一 NIC

```console
$ osinfo-domain generate debian12 --network vps --mac 52:54:00:aa:bb:cc --model virtio
$ osinfo-domain generate debian12 --bridge br0
```

ライブラリでは `Options.Network` / `Options.Bridge` / `Options.MAC` / `Options.NICModel` を使います。

### 複数 NIC / VLAN / MTU / multiqueue

```go
profile, err := domain.New(db, "debian12", domain.Options{
	UUID: instanceUUID,
	Interfaces: []domain.Interface{
		// 公開 NIC: libvirt ネットワーク + vhost multiqueue + MTU 1500
		{Network: "public", MTU: 1500, Queues: 2},
		// プライベート NIC: ブリッジ + VLAN 42
		{Bridge: "br-private", VLANs: []uint{42}},
	},
})
```

CLI では `--nic` を繰り返します（1 つが 1 NIC、カンマ区切りの key=value）。

```console
$ osinfo-domain generate debian12 \
    --nic network=public,mtu=1500,queues=2 \
    --nic bridge=br-private,vlan=42 \
    --nic mac=52:54:00:aa:bb:cc,link=down
```

| フィールド | 意味 | 既定 |
| --- | --- | --- |
| `network` | libvirt ネットワーク名 | `default`（bridge 未指定時） |
| `bridge` | ホストブリッジ名 | — |
| `portgroup` | ネットワークの portgroup | — |
| `model` | NIC モデル | OS に応じて virtio / e1000e など |
| `mac` | MAC アドレス | UUID と NIC 番号から決定的に生成 |
| `mtu` | ゲスト側 MTU | 未設定（libvirt 任せ） |
| `vlan` | 802.1Q タグ（複数指定可） | なし |
| `target` | ホスト側 tap 名の希望 | 自動 |
| `link` | `up` / `down` | 未設定 |
| `queues` | vhost-net multiqueue 数（virtio のみ） | なし |

- MAC アドレスは `52:54:00:` + UUID / NIC インデックスのハッシュで生成するため、define し直しても変わりません（DHCP 予約が安定）。明示指定もでき、重複はエラーになります。
- `queues` は virtio のみ有効です。vCPU 数に合わせるのが一般的です（`--vcpus 4` + `queues=4`）。
- VLAN タグは bridge（または direct）接続で使います。libvirt ネットワーク接続で VLAN を変える場合は、ネットワーク定義側の portgroup を指定してください。
- 帯域制限（QoS）はライブラリの `Interface.Inbound` / `Interface.Outbound`（bytes/秒、`Average` 必須）で指定します。`--nic` では未対応です。
- ゲスト内の静的 IP やルーティングは libvirt の domain XML ではなく、cloud-init やゲスト OS 側で設定してください。

## 既定値の決め方（osinfo-db との対応）

継承は `derives-from` と `clones` を再帰的に辿り、近い親の定義を優先します（libosinfo の `osinfo_os_get_devices()` / `osinfo_os_get_firmware_list()` / `osinfo_os_get_resources()` と同じ考え方）。

| 項目 | 決定方法 |
| --- | --- |
| アーキテクチャ | 指定がなければ `x86_64` → `aarch64` → OS が持つ最初のアーキテクチャ。指定アーキテクチャが osinfo に無い場合は警告してそのまま使用 |
| マシンタイプ | OS が `qemu.org/chipset/x86/q35` を広告していれば `q35`、x86 は `pc`、aarch64/riscv64 は `virt`、ppc64le は `pseries`、s390x は `s390-ccw-virtio` |
| ファームウェア | そのアーキテクチャの BIOS が `supported="false"` なら EFI。Windows 11 は EFI + secure boot + TPM 2.0 |
| メモリ / vCPU / ディスク | `recommended` → `minimum` → 既定値（1 GiB / 1 / 10 GiB）。`inherit="true"` は親 OS の値で補完 |
| ディスクバス | virtio-block 対応（または Linux）なら `virtio`、q35 か非 x86 なら `sata`、それ以外は `ide` |
| NIC | virtio-net 対応（または Linux）なら `virtio`、なければ `e1000e` → `e1000` → `rtl8139` の順で対応デバイスを選択 |
| ビデオ | 対応デバイスに `qxl` があれば `qxl`、virtio-gpu 対応なら `virtio`、それ以外は `vga` |
| サウンド | `ich9-hda` → `ich9`、`ac97`、`ich6`、`es1370` の中から対応デバイスを選択（情報がなければ追加しない） |
| USB | xhci（`qemu-xhci` / `nec-xhci`）対応なら `qemu-xhci` コントローラを追加 |
| その他 | virtio-balloon / virtio-rng / virtio-serial + QEMU guest agent、SPICE 利用時は spicevmc チャネル、Linux はシリアルコンソール、グラフィックス有効時はタブレット入力、Windows Vista 以降は Hyper-V enlightenments |

osinfo-db が情報を持たない項目は保守的なフォールバック（`vga`、`e1000`、`ide` など）を使い、その旨を注記として出力します。

## VPS 管理プログラムから使う

osinfo-db はプロセス起動時に一度だけ読み込み、インスタンス作成のたびに `domain.New` で `Profile` を作り、`XML()` / `MarshalDocument()` の結果をそのまま `DomainDefineXML` に渡せます。`osinfo.DB` は読み込み後に不変なので、複数の goroutine から並行に利用できます。

```go
// 起動時（サービス全体で 1 つ）
db, err := osinfo.Load("/usr/share/osinfo")
if err != nil {
	return err
}

// インスタンス作成時（リクエストごと）
profile, err := domain.New(db, "debian12", domain.Options{
	Name:     "vps-1001",
	UUID:     instanceUUID,              // インスタンスごとに一意
	Memory:   2 << 30,                   // 2 GiB
	VCPUs:    2,
	DiskPath: "/srv/vps/vps-1001.qcow2", // プラットフォーム側のディスク
	Network:  "vps",
})
if err != nil {
	return err
}
document, err := profile.MarshalDocument()
if err != nil {
	return err
}

// go-libvirt
dom, err := conn.DomainDefineXML(ctx, string(document))
```

- `UUID` を省略するとランダムな v4 を生成します。MAC アドレスは UUID から決定的に導出するため、同じインスタンスを define し直しても MAC が変わりません（DHCP 予約が壊れません）。明示指定は `Options.MAC` / `--mac`。
- `Options.DomainType`（既定 `kvm`）で `<domain type="...">` を変更できます。
- 複数 NIC・VLAN・MTU・multiqueue・QoS は `Options.Interfaces` で指定します（詳細は上の「ネットワーク設定」）。
- ライブマイグレーションする場合は `Options.CPUModel` に `host-model` か、`Skylake-Client` などの具体的なモデル名（`mode="custom"` で出力）を指定してください。既定の `host-passthrough` はホスト CPU をそのまま見せるため、異種ホスト間の移行には向きません。
- ディスクイメージは作成しません。プラットフォーム側で qcow2 などを用意して `DiskPath` を指定してください（省略時は `/var/lib/libvirt/images/<name>.qcow2`）。
- 追加のデバイス（cloud-init の NoCloud ディスク、`<sysinfo>`、`<qemu:commandline>` など）を足したい場合は `profile.Domain()` で `*libvirtxml.Domain` を取り出して編集し、`Marshal()` してください。

```go
dom := profile.Domain()
dom.Devices.Disks = append(dom.Devices.Disks, seedDisk())
data, err := dom.Marshal() // libvirt.org/libvirt-go-xml
```

- osinfo-db をバイナリに埋め込む場合は `LoadFS` を使います（`embed.FS` / `fstest.MapFS` / `os.DirFS` に対応）:

```go
//go:embed osinfo-db
var osinfoFS embed.FS

db, err := osinfo.LoadFS(osinfoFS, "osinfo-db")
```

- 実際に複数インスタンスを生成する例: [`examples/vps/main.go`](examples/vps/main.go)

主な API:

- `osinfo.Load(dir string) (*osinfo.DB, error)` — ディレクトリから osinfo-db を読み込む（`.xml.in` と `.d` ディレクトリ内の断片ファイルにも対応）
- `osinfo.LoadFS(fsys fs.FS, root string) (*osinfo.DB, error)` — `embed.FS` など任意のファイルシステムから読み込む
- `(*osinfo.DB).Lookup(query string) (*osinfo.OS, error)` — フル ID / short-id / 名前で検索
- `(*osinfo.OS).ResourcesFor(level, arch)` — 継承を解決したリソース要件
- `(*osinfo.OS).Devices()` / `SupportsVirtio(class)` / `SupportsDeviceNamed(name)` — 継承を解決した対応デバイス
- `domain.New(db, os, opts) (*domain.Profile, error)` — 既定値の解決（`Profile` は解決結果と `Notes` を保持）
- `domain.Generate(db, os, opts) (string, error)` — 解決と XML 生成を一度に行う簡易 API
- `(*domain.Profile).Domain() *libvirtxml.Domain` — 自由に編集できる XML 構造体
- `(*domain.Profile).XML() (string, error)` / `MarshalDocument() ([]byte, error)` — 完全な XML ドキュメント

## テスト

```console
$ make test        # 単体テスト（同梱の osinfo-db フィクスチャ使用）
$ make vet
$ make fmt-check
```

本物の osinfo-db に対する統合テスト:

```console
$ make test-integration OSINFO_DB_DIR=/usr/share/osinfo
# または
$ OSINFO_DB_DIR=$HOME/src/osinfo-db go test -run 'RealDatabase' -v ./...
```

統合テストでは、代表的な OS（Fedora、Windows 7/11/XP、CentOS、Ubuntu、Debian、Alpine、FreeBSD、RHEL、openSUSE）について XML を生成し、`virt-xml-validate` がインストールされていれば libvirt 公式スキーマで検証します。さらに、その osinfo-db に含まれる **すべての OS** についてドメインを生成できることも確認します。

## 制限事項

- インストールスクリプト（kickstart / preseed / unattend など）の生成は行いません
- ネットワークインストール（`<tree>` の kernel/initrd を使った起動）やドライバ注入（virtio-win など）は未対応です
- ディスクイメージは作成しません。`--disk` / `Options.DiskPath` のパスを用意するか、`qemu-img create` などで作成してください
- MAC アドレスは既定で `52:54:00:` + UUID のハッシュから生成します。既存インスタンスの MAC を固定したい場合は `Options.MAC` / `--mac` を明示してください
- 継承は libosinfo と同じく `derives-from` と `clones` のみを辿ります（`upgrades` は対象外）
- osinfo-db に情報がないデバイスは「非対応」とみなしてフォールバックします（例: qxl の記載がない OS は vga）
- EFI は libvirt のファームウェア自動選択（`<os firmware="efi">`）を使うため、libvirt 8.1 以降とファームウェア記述子（`/usr/share/qemu/firmware` など）が必要です
- `libvirt.org/libvirt-go-xml` は v7.4.0（Go modules で取得できる最新版）を使用しています

## ライセンス

- 本リポジトリのコード: MIT
- 依存ライブラリ [`libvirt.org/libvirt-go-xml`](https://pkg.go.dev/libvirt.org/libvirt-go-xml): MIT
- osinfo-db のデータ: libosinfo プロジェクトのライセンス（LGPL-2.1+ / GPL-2.0+）。本リポジトリには同梱せず、`testdata/` にはテスト用の最小フィクスチャのみを含みます。
