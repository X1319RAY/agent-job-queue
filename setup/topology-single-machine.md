# 手順書: 1台構成(server と worker を同じマシンに置く)

`topology.kind: single_machine` の場合の手順です。お試しや、常時稼働のマシンが無い場合に使います。
どの OS でも同じ流れです。`<...>` は `local/environment.yaml` の値に読み替えてください。

- server は `127.0.0.1:<port>` でだけ待ち受けます(Tailscale は不要)。
- このマシンが起動していないと、ジョブは処理されません(常時稼働のマシンを用意したら server_plus_workers に移ります)。

## M1. バイナリを用意する
GitHub の Releases から、OS に合うファイル(`ajq_<版>_<os>_<arch>`、Windows は `.exe`)を取ります。
リポジトリが非公開の間は、ブラウザで GitHub にログインしてダウンロードするか、`gh release download --repo X1319RAY/agent-job-queue --pattern '*<os>_<arch>*'` を使います。
`SHA256SUMS` と照らして、ファイルが壊れていないことを確かめます。Go 1.26 以上があれば、`go build -o ajq ./cmd/ajq` でソースからも作れます。
取ったファイルを `ajq`(Windows では `ajq.exe`)という名前で置きます。
確認: `./ajq version`

## M2. ディレクトリ
`data_dir`、`artifacts_dir`、`allowed_workdirs` を作ります。db と tokens.json の置き場所(`server.db_path`、`server.tokens_file`)も決めます。
確認: すべて存在し、このユーザーが書き込める。

## M3. トークン
`ai_operator.may_handle_tokens` が true なら AI、false なら人が実行します。トークンの値は表示されません。
```bash
ajq token new --out ~/.config/ajq/<client name>.token   # 人用。ajq job は AJQ_TOKEN_FILE で使う
ajq token new --out <token_file>                        # worker 用
```
表示された2つの sha256 から、AI が tokens.json を作ります(人: `jobs:read, jobs:create, jobs:approve, jobs:cancel`、worker: `worker`)。tokens.json のトップレベルに `"version":1` を置く。`jobs:approve` には質問票で明示した所有者の `"approve_unlimited":true` または [代理承認の上限](../docs/api.md) の片方だけを設定する。

廃止された `workdirs` など未知のキーがあると起動できません。`allowed_workdirs` はワーカー側で設定します。

確認: tokens.json にトークンの値そのものが無い。2つのトークンファイルが本人だけ読める(Linux / macOS は 0600)。

## M4. server を起動する
```bash
./ajq server --db <server.db_path> --tokens <server.tokens_file> --listen 127.0.0.1:<port>
```
常駐させる場合は、OS に合わせて登録します(Linux: deploy/systemd の例で `AJQ_LISTEN=127.0.0.1:<port>`、Windows: スタートアップフォルダーのショートカット(docs/operations.md)、macOS: launchd)。
確認: `curl -s http://127.0.0.1:<port>/healthz` が `{"status":"ok"}`。

## M5. worker を起動する
AI が environment.yaml から worker.json を作ります(`server_url: http://127.0.0.1:<port>`。書式は examples/worker.example.json)。
```bash
./ajq worker --config <config_file>
```
確認: `worker started` が出る。

## 動作確認
setup/topology-linux-server-windows-worker.md の V1・V2 と同じです(`AJQ_URL=http://127.0.0.1:<port>`、`AJQ_TOKEN_FILE=~/.config/ajq/<client name>.token`)。
CLI が1種類しか無い場合、別ベンダーのレビュー(V2)はできません。`auto_review: false` で V1 だけ行います。

セッションを使う場合はサーバーを先に更新し、続いてワーカーを更新します。専用スコープは不要です。履歴消失の判定設定は[運用手順](../docs/operations.md)を参照してください。

## 任意の Antigravity CLI (agy)

ワーカーと同じユーザーでログインし、[Linux の設定例](../examples/worker.linux.example.json) のように
`agents` に `"agy"` を追加します。`agy.command` は実行ファイルの絶対パス 1 個だけを指定します。
有効にする前に [実機確認項目](../docs/open-questions.md#agy) を確認してください。

- ワーカーは agy にだけ `GEMINI_FORCE_FILE_STORAGE=true` を追加します。ワーカーの HOME と agy の認証済み HOME が異なる場合、`agy.home` に後者の絶対パスを指定してワーカーを再起動します。省略時はワーカーの HOME を引き継ぎます。指定先はワーカーの実行ユーザーが読み書きできるディレクトリとし、作業ディレクトリや成果物ディレクトリとは分けます。CLI が認証ファイルを見つけられない場合は、同じ実行ユーザー・HOME・ファイル認証モードで確認します。
- プロンプトは `-p` で渡すため、プロセス引数を閲覧できる利用者に注意してください。
- light / standard / deep は effort の low / medium / high に対応します。モデル表とジョブで指定がなければ CLI の既定モデルを使います。無料枠の残量や課金は ajq では制御しません。
- read_only は plan と全書き込み禁止、workspace_write は accept-edits と成果物ディレクトリの追加を使います。両方で端末サンドボックスを要求し、端末コマンド全般、MCP、ブラウザー実行とダウンロードを禁止します。ビルドやテストの実行が必要な仕事には向きません。
- 会話 ID でレーンを継続します。レビュー補助には別担当のジョブで `"review_agent":"agy"` を指定します。agy 作成分の既定レビュアーは claude です。

## 任意の MCP 連携

質問票の mcp_gateway が requested=true の場合も、通常のセットアップでは希望と接続先だけを記録します。サーバーマシン上の専用 UID とシステムサービスが必要です。Windows ワーカーや普段のユーザーサービスには追加しません。[運用手順](../docs/operations.md#mcp-ゲートウェイの運用)に沿ってユーザーが上流資格情報を用意し、M7 の隔離と承認境界を確認します。許可リストは空から開始します。接続コードと client_secret の作成・入力、確認済みの写しの公開はユーザーが行います。秘密値を質問票や会話に記録しません。

## 任意のプロジェクト終了通知

`server.idle_escalation` が true ならオーケストレーターを設定し、サーバーの起動引数に `--idle-escalation` を加えます。[運用手順](../docs/operations.md#プロジェクトの終了を上申する)
