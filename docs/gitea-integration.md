# Gitea 連携と管理 UI の設定ガイド

Gitea と `gitea-actions-vm` を接続するときに、**Gitea 側で何を設定し、
管理 UI 側のどこに同じ値を入れるか** をスクリーンショットで説明します。

## 全体像

```text
Gitea リポジトリ
  ├─ Actions → Runners の Registration Token ─┐
  └─ Webhooks → Workflow Jobs ───────────────┐│
                                             ││ 同じ値を UI に入れる
                                             ▼▼
管理 UI (http://127.0.0.1:8080)
  └─ 概要 → Gitea 連携
        ├─ Gitea URL
        ├─ ランナー登録トークン
        └─ Webhook シークレット
                 │
                 │ MGMT API → gRPC
                 ▼
gitea-actions-vm run (controller)
  ├─ bbolt: controller.db
  ├─ gRPC: 127.0.0.1:9090
  └─ webhook: 127.0.0.1:8081/webhook
```

## 1. Gitea でランナー登録トークンを発行する

Gitea のリポジトリ（または組織／インスタンス）で:

1. **Settings** → **Actions** → **Runners**
2. **Create new Runner** を押す
3. 表示された **Registration Token** をコピー

![Gitea の Runners 画面](gitea-runners.png)

このトークンは、VM 内の gitea-runner が Gitea に登録するために使います。
リポジトリ単位で発行した場合、そのリポジトリのジョブだけが対象です。

## 2. 管理 UI の「Gitea 連携」に入力する

controller と管理 UI を起動します。

```console
$ gitea-actions-vm run      # controller
$ gitea-actions-vm serve    # 管理 UI/API
```

ブラウザで <http://127.0.0.1:8080> を開き、**概要** → **Gitea 連携** を設定します。

![管理 UI の Gitea 連携](management-ui-gitea.png)

| UI の項目 | 入れる値 |
| --- | --- |
| Gitea URL | Gitea のベース URL。**ゲストから到達できる URL**（例 `https://gitea.example.com`） |
| ランナー登録トークン | 手順 1 でコピーした Registration Token |
| Webhook シークレット | ランダムな文字列（Gitea 側にも同じ値を設定） |
| Webhook URL | Gitea に登録する公開 URL。空欄なら `GAV_WEBHOOK_ADDR` / `GAV_WEBHOOK_URL` から自動。編集可 |

- トークン／シークレットは **空欄なら既存値を維持** します。
- **Gitea 設定を保存** を押すと、controller の bbolt（`controller.db`）に保存されます。
- 既に設定済みの場合は「接続設定済み」「webhook 署名設定済み」のバッジになります。
- `127.0.0.1` は Gitea サーバ自身を指すため、ゲストから接続する場合は
  Gitea のホスト名／IP を指定してください。

## 3. Gitea に webhook を登録する

Gitea のリポジトリで:

1. **Settings** → **Webhooks** → **Add Webhook** → **Gitea**
2. 以下を入力

![Webhook の Target URL と Secret](gitea-webhook-target.png)

| Gitea の項目 | 値 |
| --- | --- |
| Target URL | 管理 UI の Webhook URL（例 `http://<controller>:8081/webhook`） |
| HTTP Method | `POST` |
| POST Content Type | `application/json` |
| Secret | 管理 UI の「Webhook シークレット」と同じ値 |
| Active | オン |

3. **Custom Events** を選び、**Workflow Jobs** だけをチェック
4. **Add Webhook**

![Workflow Jobs を選択](gitea-webhook-events.png)

> Gitea のラベルは **Workflow Jobs**（複数形）ですが、イベント名は
> `workflow_job` です。`Workflow Run` ではありません。

### 内部アドレスへ配信する場合

Gitea から `127.0.0.1` や `192.168.x.x` へ webhook を送る場合は、Gitea の
`app.ini` に許可リストを追加して再起動します。

```ini
[security]
ALLOWED_HOST_LIST = 127.0.0.1,192.168.122.1
```

Gitea 27 以前は `[security]` ではなく `[webhook]` でした。Gitea 28 では
`[security]` を使ってください。

## アカウント／インスタンス全体で使う

Gitea のランナー登録と webhook は、次のスコープで設定できます。

| スコープ | ランナー登録トークン | webhook |
| --- | --- | --- |
| リポジトリ | リポジトリ Settings → Actions → Runners | リポジトリ Settings → Webhooks |
| 組織 | 組織 Settings → Actions → Runners | 組織 Settings → Webhooks |
| インスタンス全体 | `/-/admin/actions/runners` | `/-/admin/hooks` → **System Webhooks** |
| ユーザーアカウント | ユーザー単位の Actions ランナーはなし | ユーザー単位の Actions webhook はなし |

「アカウント全体」を Gitea の **インスタンス全体** の意味で使うなら可能です。
管理画面の **Site Administration** から設定します。

### インスタンス全体のランナートークン

`/-/admin/actions/runners` → **Create new Runner** で発行したトークンを、
管理 UI の「ランナー登録トークン」に入れます。

![インスタンス全体の Runners](gitea-admin-runners.png)

このトークンで登録したランナーは、**すべてのリポジトリ** のジョブを受けられます。
どのジョブを拾うかはプロファイルのラベルで制御します。

### インスタンス全体の System Webhook

`/-/admin/hooks` → **Add Webhook** → **Gitea** で **System Webhook** を作成します。
Target URL・Secret はリポジトリ webhook と同じです。

![System Webhook の URL と Secret](gitea-admin-webhook-target.png)

**Custom Events** → **Workflow Jobs** を選択します。

![System Webhook の Workflow Jobs](gitea-admin-webhook-events.png)

System Webhook は **すべてのリポジトリ** のイベントを送るため、管理 UI 側は
1 つの Gitea URL・登録トークン・webhook シークレットで全リポジトリを扱えます。
リポジトリごとに webhook を追加する必要はありません。

Gitea 28.4.0 で実際に System Webhook を作成し、リポジトリの
`workflow_job`（`action=queued`, labels=`ubuntu-24.04`）が届くことを確認済みです。

> ユーザーアカウント単位の Actions webhook は Gitea にありません。
> 個人アカウント配下の全リポジトリを対象にしたい場合は、管理者の
> System Webhook か、組織の webhook を使ってください。

### 注意点

- インスタンス全体の登録トークンは強い権限を持つため、管理 UI へのアクセスを
  制限し、bbolt（`controller.db`, 0600）とバックアップを保護してください。
- System Webhook は全リポジトリ分のイベントが流れるため、不要なら
  リポジトリ／組織単位の webhook にしてください。
- 複数の Gitea インスタンスを 1 つの controller で混在させる場合、現在の
  UI は Gitea 設定を 1 系統しか持てません。その場合はプロファイル単位の
  Gitea 設定が必要になります。

## 4. ラベル設定（プロファイル）を合わせる

Gitea の `runs-on` と、管理 UI のプロファイルのラベルを一致させます。

![ラベル設定](usage-profile-modal.png)

- `runs-on: ubuntu-24.04` → ラベル `ubuntu-24.04`
- UI では自動的に `ubuntu-24.04:host` に正規化されます
- イメージ、ブリッジ、IP レンジ／DHCP、vCPU、メモリ、ディスクを設定
- プールサイズは on-demand では同時実行上限、pool では維持台数

## 5. 動作確認

1. Gitea の Webhook 画面 → **Recent Deliveries**
   - `workflow_job` が **202** で成功していること
2. 管理 UI の「Gitea 連携」バッジが設定済みになっていること
3. `runs-on` を合わせて push
4. 管理 UI の「ランナー VM」に VM とジョブ ID が表示されること
5. ジョブ完了後、VM が削除されること

## 設定値の対応表

| Gitea 側 | 管理 UI 側 |
| --- | --- |
| Gitea の URL | Gitea URL |
| Runners の Registration Token | ランナー登録トークン |
| Webhook の Secret | Webhook シークレット |
| Webhook の Target URL | UI の Webhook URL（controller の 8081 など） |
| `runs-on` | プロファイルの Gitea ラベル |

## トラブルシューティング

| 症状 | 確認すること |
| --- | --- |
| Webhook が 401 | Gitea と UI の Secret が一致しているか |
| Webhook が 503 | UI の Webhook シークレットが未設定 |
| Webhook が接続できない | Target URL が **8081**（controller）か、`run` が起動しているか |
| `no matching profile` | ジョブのラベルとプロファイルのラベルが一致しているか |
| ランナーが現れない | UI の Gitea URL がゲストから到達できるか、登録トークンのスコープ |
| 管理 UI が 502 | `run` の起動、`GAV_GRPC_ADDR` / `GAV_GRPC_TOKEN` の一致 |
| Webhook が `Workflow Jobs` に来ない | Gitea 側で `Workflow Jobs` を選択したか、`ALLOWED_HOST_LIST` |

## セキュリティ

- bbolt（`controller.db`）は 0600 で、登録トークン／シークレットを含みます。
- controller gRPC は既定で loopback（`127.0.0.1:9090`）です。
  `GAV_GRPC_TOKEN` を `run`/`serve` で共有してください。
- 管理 UI を外部公開する場合は `GAV_HTTP_TOKEN` と TLS 終端を併用してください。
- 登録トークンは最小スコープ（リポジトリ／組織）で発行し、必要に応じてローテーションしてください。
