# agent-job-queue (`ajq`)

ベンダーの違う CLI 型の AI エージェント(Claude Code CLI、Codex CLI など)に、人の仲介なしで
**依頼 → 作成 → レビュー → 修正 → 報告** を回させるための、**確実に実行されるジョブキュー** です。

会話を中継するチャットではありません。次の4つを区別して記録します。

| 区別 | どこで分かるか |
| --- | --- |
| 届いた | ワーカーが claim した(`claimed` イベント、`state=running`) |
| 始まった | CLI を起動した直後の最初のハートビート(`started_at`) |
| 終わった | complete / fail(`state=succeeded`、または再試行・`dead`) |
| 合格した | 別ベンダーのレビューで approved(ルートジョブの `review_status=approved`) |

> 状態: 最新のタグは v0.4.0(次のリリースは v0.5.0 で、変更は [CHANGELOG.md](CHANGELOG.md) にまとめています)。作者の環境(Linux のサーバー + Windows のワーカー)で、実際のジョブの依頼に使っています。
> ただし、すべての前提を実機で確かめ終えたわけではありません。
>
> - **実機で確認済み**: produce → review → fix の一周、サインイン時のワーカーの自動起動、read_only の claude が編集系ツールを使えないこと
>   ([docs/open-questions.md](docs/open-questions.md) の C4〜C7)。
> - **Windows 実機の残りの検証項目(フェーズ2)**: Claude / Codex の resume、タイムアウト時の子プロセスの終了、長いプロンプト、
>   利用上限のエラー文言、ネットワーク断からの outbox の復旧、Tailscale ACL、成果物ディレクトリの改名など。一覧は
>   [docs/open-questions.md](docs/open-questions.md) の「フェーズ2の検証項目」にあります。
> - **MCP ゲートウェイ**: 実装は M6 まで。外部チャット AI との実接続を進めている途中で、M7 の全項目は完了していません(下の「外部チャット AI から使う」を参照)。

> このツールは、作者が AI(Claude Code)に作らせ、作者の環境で実際に使いながら確かめているものです。
> AI のエージェントにファイルの変更やコマンドの実行をさせるので、作業ディレクトリと権限の設定を確かめたうえで、
> 自己責任で使ってください(ライセンスは [MIT](LICENSE) で、保証はありません)。

## 手法

- **pull 型**: ワーカーが API にジョブを取りに行きます。ワーカー側では受信ポートを開けません。
- **リースとフェンシング**: claim したワーカーは期限付きのリースを持ち、ハートビートで延長します。
  報告は「今リースを持っている試行」(`lease_owner` と `attempt` の一致)からだけ受け付けます。
- **少なくとも1回の配信 + 冪等な結果**: 登録は `idempotency_key` で、報告は試行番号で重複を吸収します。
  結果はまずワーカーの送信待ちファイル(outbox)に書き、届いてから消します。
- **完了は機械的に判定**: プロセスの終了コード、CLI の構造化された最終結果、成果物の有無、出力スキーマの検証で判定します。AI の自己申告は使いません。
- **レビューループは状態機械が制御**: produce の成功 → 別ベンダーが読み取り専用で review →
  changes_requested なら作成者のセッションを再開する fix → … → 上限・blocked・同じ指摘の繰り返しで escalated。
- **CLI は本人のログインのまま呼び出す**: 別途の LLM API 契約や SDK は使いません。

## 画面(ブラウザ UI)

サーバーのブラウザ UI から、ジョブの一覧・詳細の確認、承認、取り消し、新規登録、モデル対応表の編集ができます。画面上部の「トークン」から登録済みトークンの権限を確認でき、`tokens:write` を持つトークンなら新しいトークンの発行(値は一度だけ表示)と既存トークンの表示名の変更ができます。スマートフォンでも使えます。

![ジョブ一覧(デスクトップ)](docs/images/promo/01-list-desktop.png)

*ジョブの一覧。依頼元と担当(Agent@Machine)、状態を一目で確認できます。*

![ジョブの詳細パネル](docs/images/promo/02-detail-desktop.png)

*詳細パネル。回答、成果物、プロンプトを確認し、「続きを依頼」や「複製して新規」に進めます。*

![新規ジョブの登録フォーム](docs/images/promo/03-new-job.png)

*新規ジョブ。担当、実行環境(ワーカー)、tier、権限を選んで登録します。*

![モデル対応表](docs/images/promo/06-models.png)

*ワーカーの接続状況と、モデル対応表。tier(light / standard / deep)をエージェントごとの実モデルに対応づけます。*

<img src="docs/images/promo/05-list-mobile.png" alt="ジョブ一覧(モバイル)" width="280">

*モバイルでの一覧。*

## 構成

![2つの構成: 1台に ajq server と worker を置く単一マシン構成と、常時稼働のサーバーと作業用 PC に分ける構成。どちらも依頼元(Muse など)は VPN と SSH で ajq job を使い、ワーカーがサーバーからジョブを取りに行って Claude Code / Codex の CLI を起動する](docs/images/topologies.png)

```text
[サーバー: Ubuntu など]  ajq server(HTTP + SQLite WAL、Tailscale の内側だけ)
        ▲  claim / heartbeat / complete / fail(ワーカーから取りに行く)
[ワーカー: Windows など]  ajq worker
        ├─ claude -p ... --output-format json
        └─ codex exec --json ...
```

1つのバイナリ `ajq` が、サーバー・ワーカー・回収処理・管理コマンドを兼ねます。
1台に server と worker を両方置く構成も、別々のマシンに分ける構成も取れます。

## 前提

使う前に、次の条件を満たしているか確認してください。

- **閉じたネットワークの内側で使う**: API は TLS なしの HTTP で、守りは Bearer トークンだけです。
  - マシンを分ける構成では、サーバーとワーカー(と依頼する端末)を同じ [Tailscale](https://tailscale.com/) のネットワーク(tailnet)に入れ、サーバーは Tailscale の IP だけで待ち受けます。
  - 1台の構成なら Tailscale は要りません(既定の待ち受けは `127.0.0.1:8080`)。
  - API をインターネットに公開しないでください(Tailscale Funnel やポート開放も含めて)。
- **AI の CLI がインストール済みで、本人のアカウントでログインしている**: ワーカーのマシンに [Claude Code](https://docs.claude.com/en/docs/claude-code) の CLI と [Codex](https://github.com/openai/codex) の CLI(どちらか一方でも可)。
  - 別途の API キーは使いません。各 CLI のサブスクリプションの利用枠を消費します。
  - 自動レビューは別ベンダーの CLI が行うので、両方あるとレビューループまで使えます。
- **確かめた OS**: サーバーは Linux(Ubuntu 24.04)、ワーカーは Windows 11 と Linux。macOS 向けのバイナリも配布していますが、動作は確かめていません。
- **個人用の道具**: ワーカーは普段使いのユーザーのまま動き、エージェントはそのユーザーが触れるものに触れます。
  範囲を絞るのは、ワーカーの `allowed_workdirs`、ジョブの `permission`、各 CLI の権限設定です([ADR-0005](docs/adr/0005-worker-runs-as-everyday-user.md))。
  複数の人で共有する使い方は想定していません。
- **ソースからビルドする場合だけ**: Go 1.26 以上。

## セットアップ(AI に任せる場合)

1. `setup/environment.template.yaml` を `local/environment.yaml` にコピーする(git の管理対象外)。
2. 各マシンで、AI エージェントに [setup/SETUP_PROMPT.md](setup/SETUP_PROMPT.md) のプロンプトを渡す。
   AI が質問票(Q1〜Q16)で構成を聞き取って `environment.yaml` に記入し、構成ごとの手順書に従ってセットアップする。

| 構成 | 手順書 |
| --- | --- |
| 1台に server と worker | [setup/topology-single-machine.md](setup/topology-single-machine.md) |
| 常時稼働の Linux サーバー + Windows の作業マシン | [setup/topology-linux-server-windows-worker.md](setup/topology-linux-server-windows-worker.md) |

人が自分でセットアップする場合も、同じ質問票と手順書を使えます。

## クイックスタート(1台で試す)

`ajq` は GitHub の Releases から取るか(`ajq_<版>_<os>_<arch>`)、`go build -o ajq ./cmd/ajq` で作ります。

```bash
mkdir -p ~/.config/ajq
./ajq token new --out ~/.config/ajq/me.token   # 最初のトークン。表示される sha256 を tokens.json に書く
cp examples/tokens.example.json tokens.json    # sha256 を書き換える
./ajq server --db ajq.db --tokens tokens.json  # 既定は 127.0.0.1:8080
```

2つ目からのトークンは、このトークン(例では `reed`。`tokens:write` を持つ)で画面にログインし、「トークン」→「新しいトークンを発行」から作れます。

別の端末から:

```bash
export AJQ_URL=http://127.0.0.1:8080 AJQ_TOKEN_FILE=~/.config/ajq/me.token
./ajq job submit -f examples/job.example.json
./ajq job list
```

ブラウザでは `http://127.0.0.1:8080/ui/` を開き、トークンファイルの中身を入力すると、キューを確認できます。トークンに権限があれば、承認・取り消し・ジョブの登録もできます。
画面の言語はブラウザの設定が既定で、言語選択から日本語と English を切り替えられます。選択はブラウザに記憶されます。

> **Tailscale 越しに画面を使うなら HTTPS を推奨します。** Tailscale が通信を暗号化していても、`http://` のアドレスはブラウザから安全なコンテキスト(secure context)とは見なされず、PWA としてのインストールなどが使えないことがあります。Tailscale Serve で tailnet の内側だけを HTTPS にできます(Funnel やインターネットへの公開、トークン認証の変更は要りません)。手順とロールバックは [docs/operations.md](docs/operations.md#ブラウザ-ui-を-https-で開く任意) を参照してください。1台の構成(`127.0.0.1`)や Tailscale を使わない構成は、今までどおり HTTP のままで使えます。

ワーカーは `examples/worker.example.json` を元に設定ファイルを作り、`ajq worker --config worker.json` で起動します。
同時に動かすジョブ数は、書き込むジョブ(`workspace_write`)を `concurrency`(既定 1)で、読むだけのジョブ(`read_only`)を別枠の `read_only_concurrency`(既定 8)で制限します。読むだけのジョブは `concurrency` に数えません。詳しくは [docs/operations.md](docs/operations.md#同時実行数) を参照してください。
本番の構成(systemd、Tailscale ACL、Windows のサインイン時の起動)は [docs/operations.md](docs/operations.md) を参照してください。
自分の AI(Muse など)からジョブを依頼させる方法は [docs/muse-integration.md](docs/muse-integration.md) にあります。

## 外部チャット AI から使う(MCP ゲートウェイ)

`ajq mcp serve` は、外部のチャット AI(Claude.ai や ChatGPT など)から MCP でジョブを**提案**させる別プロセスのゲートウェイです。ajq server とは別のシステムユーザー・別プロセスで動かします。設計は [docs/mcp-gateway-design.md](docs/mcp-gateway-design.md)、設定と運用は [docs/operations.md](docs/operations.md#mcp-ゲートウェイの運用)、上流 API の制限は [docs/api.md](docs/api.md#外部-mcp-の入口) にあります。

> **実装は M6 まで。実機での確認(M7)は途中で、全項目は終わっていません。** 隔離と承認境界の確認、提案 → 承認 → 公開した写しの照会の一巡、外部公開の経路、各提供元との接続の細部は、まだ確かめ終えていません。外部に公開する場合は、参加者と作業場所を絞り、すべての提案を人が承認する運用にしてください。動作を保証するものではありません([docs/open-questions.md](docs/open-questions.md) の U-M3〜U-M9)。

提供するツールは次の4つだけです。承認、取り消し、公開、接続コードの発行、失効は MCP からはできません。

| ツール | 内容 |
| --- | --- |
| `ajq_list_workspaces` | そのクライアントが使える作業場所の一覧 |
| `ajq_create_job` | ジョブを提案する。**常に承認待ち**で、承認されるまで実行されない |
| `ajq_get_job` | 自分が提案したジョブ1件の状態 |
| `ajq_list_jobs` | 自分が提案したジョブの一覧(新しい順、最大20件) |

- **作業場所とクライアントの権限**: 設定の `workspaces`(ワーカー側の絶対パス)と、クライアントごとの `workspaces`、`max_permission` で決まります。`permission` は、クライアントと作業場所の `max_permission` の小さい方が上限で、既定は `read_only` です。生のパスは受け付けません([examples/gateway.json](examples/gateway.json))。
- **承認必須**: 提案は人(または範囲を限った代理承認)が承認するまで実行されません。代理承認の対象は MCP 参加者の `read_only` だけです([ADR-0012](docs/adr/0012-delegated-approval.md))。
- **結果の取得**: 既定で返すのは、状態と公開用の識別子と固定のコードだけです。ワーカーの出力は、ユーザーが確認して `ajq mcp publish` で公開した写しがあるときだけ `result` として返ります。成果物の中身は返しません。
- **セットアップ**: 設定ファイル、専用ユーザー、上流トークン、参加者の登録(`ajq mcp client new`)、失効の手順は [docs/operations.md](docs/operations.md#mcp-ゲートウェイの運用) を参照してください。
- **注意**: 外部 AI が書いた依頼文は、プロンプトの先頭に出どころの印が付きます。権限の判断には使われません。許可する callback URL は提供元の管理画面の値と完全一致で設定し、変更したらサービスを再起動します。

## ディレクトリ構造

```text
agent-job-queue/
├── cmd/ajq/              # バイナリの入口(server / reap / worker / job / token / mcp)
├── internal/
│   ├── store/            # SQLite スキーマ、マイグレーション、状態遷移、レビューループ
│   ├── api/              # HTTP API(net/http)とブラウザ画面(api/ui/)
│   ├── auth/             # Bearer トークンとスコープ
│   ├── client/           # API クライアント(ワーカーと CLI が使う)
│   ├── adapter/          # CLI ごとのコマンド組み立てと結果判定(claude, codex)
│   ├── mcpgw/            # MCP ゲートウェイ(別プロセス。OAuth、ツール、公開した写し)
│   └── worker/           # ワーカー本体、プロセス管理、outbox、偽の CLI テスト
├── docs/                 # 要件、設計、状態遷移、API、運用、未決定事項、ADR(reports/ は手元だけ)
├── deploy/systemd/       # systemd ユニットの例
├── scripts/              # リリース用のビルド、サーバーの入れ替え
├── examples/             # 設定とジョブのサンプル(ダミー値)
├── setup/                # セットアップの質問票(環境記録のひな形)、AI 向けプロンプト、構成ごとの手順書
├── AGENTS.md             # AI エージェント向けの作業ルール
└── CLAUDE.md             # Claude Code 用(AGENTS.md を読み込むだけ)
```

## 開発

| 用途 | コマンド |
| --- | --- |
| テスト | `go test -race ./...` |
| 静的検査 | `go vet ./...`、`gofmt -l .` |
| Windows 向けの確認 | `GOOS=windows go vet ./...` |
| ビルド | `go build -o ajq ./cmd/ajq` |
| サーバーを作り直して再起動 | `scripts/redeploy-server.sh`(systemd ユーザーサービス。[docs/operations.md](docs/operations.md)) |
| Windows のワーカーを更新 | `scripts/update-worker.ps1 -Dir <インストール先>`(Git Bash は `update-worker.sh --dir`。[docs/operations.md](docs/operations.md#ワーカーwindows)) |
| リリース | `scripts/build-release.sh v0.1.0` の後に `gh release create`([docs/operations.md](docs/operations.md)) |

Go 1.26 以上が必要です(`go.mod` の `toolchain` 行の版が自動で使われます)。

### 依存パッケージ

| パッケージ | 理由 |
| --- | --- |
| `modernc.org/sqlite` | cgo 不要の SQLite。各 OS 向けにクロスコンパイルできる([ADR-0002](docs/adr/0002-sqlite-modernc.md)) |
| `github.com/santhosh-tekuri/jsonschema/v6` | 出力スキーマの検証。自作しない([ADR-0003](docs/adr/0003-jsonschema.md)) |
| `github.com/google/uuid` | ジョブID(UUIDv7)と Claude のセッションID。SQLite ドライバの間接依存として既に入っている |

## AI エージェント向けメモ

- 作業前に [AGENTS.md](AGENTS.md) を読んでください。
- 設計判断は `docs/adr/` を見ると把握できます。作業の経緯は、各マシンの手元の `docs/reports/`(git の管理対象外)にあります。
- 状態遷移を変えるときは、`internal/store` のテストと [docs/state-machine.md](docs/state-machine.md) を一緒に直してください。

## ライセンス

MIT

