# 設計

## 全体

```text
ajq server ──── SQLite (WAL)
   ▲   ▲
   │   └── ajq reap(systemd timer。claim の中でも同じ回収を行う)
   │ HTTP(Bearer トークン、Tailscale の内側)
ajq worker ── adapter ── claude / codex / agy(子プロセス)
```

| パッケージ | 役割 |
| --- | --- |
| `internal/store` | スキーマ、マイグレーション、すべての状態遷移、レビューループ。唯一 DB に触る |
| `internal/api` | HTTP の入口。認証とスコープの確認、JSON の変換だけを行う。ブラウザ画面(`internal/api/ui/`)も配信する |
| `internal/auth` | トークンファイル(SHA-256 ハッシュのみ)とスコープ |
| `internal/client` | API クライアント |
| `internal/adapter` | CLI ごとのコマンド組み立て(`Build`)と結果判定(`Parse`) |
| `internal/worker` | claim → 実行 → 判定 → 報告。プロセス管理、outbox、ロック |

言語と構成の判断は [ADR-0001](adr/0001-go-single-binary.md)。

## データモデル

マイグレーションは `internal/store/migrations/NNNN_*.sql`。適用済みの版は `PRAGMA user_version` で管理する。
時刻はすべて UTC の Unix ミリ秒。

### jobs

仕様案の列に加えて、次の列を持つ。

| 列 | 理由 |
| --- | --- |
| `root_id` | ワークフロー(produce とその review / fix)のまとまり |
| `review_agent` | レビュー担当の明示指定(省略時は claude⇔codex、agy→claude) |
| `not_before` | 再試行のバックオフ、一時停止明けまでの待ち |
| `target_worker` | このジョブを claim できるワーカー(NULL ならどのワーカーでも)。登録時に `target_worker` で指定する(ワーカーが2台以上なら必須)。省くと、ワーカーが1台ならそのワーカー、resume ならそのセッションを実行したワーカーをサーバーが入れる。ワークフローの子ジョブには、ルートの `target_worker`、無ければルートを実行したワーカーが入る(作業ディレクトリとセッションファイルがそのマシンにあるため)。以前の `pin_worker` を改名して一本化した(マイグレーション 0003) |
| `title` | 一覧に出る1行の説明(任意)。子ジョブはルートのものを引き継ぐ |
| `error_message` | エラーの詳細 |
| `auto_review` | produce の後にレビューを自動で行うか(既定 true) |
| `max_review_rounds` | レビュー往復の上限 N(既定 2) |
| `review_status` | ワークフローの結果。ルートジョブにだけ入る |
| `started_at`、`finished_at` | 「始まった」「終わった」の時刻 |

`failed` は保存する状態にしない(fail を受けた時点で `queued` か `dead` に移す)。失敗の記録は `job_events` に残る。
レビューの判定(approved / changes_requested)はジョブの実行状態ではなく、ルートの `review_status` で持つ。→ [state-machine.md](state-machine.md)

### job_events

状態の変化をすべて記録する追記専用の表。UPDATE と DELETE はトリガーで拒否する。
主な `type`: `created`, `approved`, `claimed`, `started`, `completed`, `failed`, `lease_expired`, `cancelled`, `budget_exceeded`, `review_status`。

### agent_status

担当ごとの一時停止。`paused_until` を過ぎるまで、その担当のジョブは claim で返さない。
`consecutive_limits` は連続して上限に達した回数で、一時停止の長さを倍々にするのに使う(成功で 0 に戻る)。

### escalations、job_ops、notify_sent

- `escalations`:キューが自分では決められないこと(dead、使用量の上限、レビューの要判断)。移行 0010 と 0014。キュー全体の上申は `job_id` を持たない。詳細には理由に応じた構造化データを入れる。オーケストレーターが閉じるかユーザーに渡す([ADR-0015](adr/0015-orchestrator-and-escalations.md))。
- `job_ops`:ジョブの構造化した印(`push`、`commit`、`network`。[ADR-0019](adr/0019-network-mark.md))。移行 0011。二度適用しても安全なように、`jobs` の列ではなく別の表にした([ADR-0016](adr/0016-push-jobs.md)、[ADR-0017](adr/0017-worker-commits.md))。
- `notify_sent`:Webhook に送った通知(1 件 1 回)。移行 0012([ADR-0018](adr/0018-webhook-notifications.md))。
- `kill_switch`:キュー全体の緊急停止(1 行、`id=1`)。移行 0013。下の「予算とキルスイッチ」。

### session_owners

CLI セッションIDごとの所有者(始めた主体)。移行 0008 で追加。ワーカーがセッションIDを報告したとき(heartbeat、complete、fail)に、最初の値だけを記録する。mode=new は登録者(review はルートジョブの登録者)、レーンのジョブはレーンの作成者、resume は再開したセッションの所有者を新しいIDに引き継ぐ。移行時は過去の mode=new ジョブ(登録者が1人に決まるもの)とレーンの世代から埋める。他人のセッションの resume、他人のレーンへのジョブは登録時に `awaiting_approval` にする(持ち主を除く)。adopt の所有者確認にも使う。

## 並行性と整合性

- すべての状態遷移は `BEGIN IMMEDIATE` のトランザクションで行う(ドライバの `_txlock=immediate`)。API の複数リクエストと、別プロセスの `ajq reap` は SQLite の書き込みロックで直列化される。`busy_timeout` は 10 秒。
- claim は、トランザクションの中で期限切れリースを回収してから、条件付きの `UPDATE ... WHERE id = (SELECT ...) AND state='queued' RETURNING` で1件だけ `running` にする。
- claim で返さないもの: `not_before` 前、`agent_status` で一時停止中の担当、別ワーカーに固定されたジョブ、同じ `agent_session_id` が実行中の resume ジョブ、ワーカーが `permissions` で求めなかった permission のジョブ。
- ワーカー内の同時実行数は permission ごとの枠で決める。`workspace_write` は `concurrency`(既定 1)、`read_only` は別枠の `read_only_concurrency`(既定 8)。片方の枠が埋まると、もう片方の permission だけを claim する。レーンの直列化とセッションの排他はサーバーの claim が受け持つので、枠とは関係なく守られる([operations.md](operations.md#同時実行数))。
- **フェンシング**: heartbeat / complete / fail は `(lease_owner, attempt)` が現在の値と一致し、かつリースが期限内のときだけ受け付ける(それ以外は 409)。`lease_owner` は認証したトークンの名前なので、別のワーカーのリースは名乗れない。`attempt` は claim ごとに増え、減ることはない。
- **冪等性**:
  - 登録: `created_by` と `request_key` (API の `idempotency_key`) に UNIQUE 制約。同じ登録者・キーで入力のハッシュが一致すれば既存ジョブを返す(200)。不一致・移行前で照合不能なら 409。
  - complete / fail の再送: 同じ試行の報告が既に記録されていれば、成功として現在の状態を返す。
  - ワークフローの子ジョブ: 冪等キーを `<root>:review:<n>`、`<root>:fix:<n>` に固定する。
- **試行回数を消費しない失敗**: `rate_limited` と `session_busy` は、`attempt` を戻す代わりに `max_attempts` を1増やす(`attempt` をフェンシングに使うため、減らさない)。`rate_limited` で試行を消費せずに再試行できるのは、1ジョブにつき `MaxRateLimitRequeues`(5)回まで。それを超えた分は `rate_limit_exhausted` として通常の失敗になり、担当も止めない。`rate_limited` かどうかは CLI 自身のエラー(stderr、codex のエラーイベント、agy の `error`)だけで判定し、モデルの応答(claude の `result`、agy の `response`)は見ない。
- **リース期限切れ**も1回の試行として数える。上限に達していれば `dead`。

## 予算とキルスイッチ

[ADR-0020](adr/0020-workflow-budget-and-kill-switch.md)。実装は `internal/store/budget.go`、`internal/store/killswitch.go`。

**ワークフローの予算**:1 つのワークフロー(ルートジョブと、その review・fix)が使える量に上限を置く。超えたらキューがジョブを止めて `dead`(`error_class=budget_exceeded`、再試行しない)にし、ルートに上申 `budget_exceeded` を作る。ルートの `review_status` は escalated になる。上限はサーバーの起動フラグで決める(0 でその上限なし)。

| 上限 | フラグ(既定) | 数え方 | 判定する時点 |
| --- | --- | --- | --- |
| 実行時間 | `--budget-runtime`(60 分) | 全試行の `claimed` から、その試行の終わり(`completed`、`failed`、`lease_expired`、`cancelled`、`budget_exceeded`)までの合計。承認待ち・キュー・バックオフの時間は数えない | claim の前。上限に達していれば次の試行を渡さない。実行中に上限に達した試行は、そのジョブのタイムアウトまで続けられる |
| claim の回数 | `--budget-claims`(6) | ワークフローのジョブが claim された回数。`rate_limited`・`session_busy` で終わった試行は数えない | claim の前。超えたジョブは渡さずに止め、次のジョブを探す |
| 同じ原因 | `--budget-same-cause`(2) | 同じ `error_class` で失敗したジョブの数(同じジョブの再試行は 1 つと数え、`max_attempts` に任せる)。`rate_limited`・`session_busy` は数えない | fail のとき。再試行に戻すはずの失敗が上限に達したら、`dead` にする |

自動レビューを有効にした場合、`max_review_rounds` が既定の 2 を超える 1 回ごとに、修正と再レビュー用の 2 claim を基準値に足す。既定フラグでは、レビュー 2 回で上限 6、3 回で 8、4 回で 10 となる。いずれも全ラウンドを進めるための claim に加え、再試行に使える 2 claim がある。上申の `max` には加算後の上限が入る。

上申の `detail` は `limit`(`runtime`、`claims`、`same_cause`)、`used`、`max`(実行時間は秒)、`agent`、同じ原因では `error_class`。同じ原因で止めたときは、エラーの種類の上申の代わりにこの上申を作る。

**キルスイッチ**:オーケストレーターか持ち主(`tokens:write`)が入れると、実行中のジョブをすべて取り消し(ワーカーは次の heartbeat の 409 で CLI を止める)、以後の claim は何も返さない。キュー中のジョブはキューに残り、解除すると再び実行される。オーケストレーターにも停止を許し、解除は持ち主だけにする。commit ジョブでワーカーがリース喪失を検知した場合、途中の変更を作業ツリーに残し、ワーカーは確認が済むまで新規 claim を保留する([運用](operations.md#キルスイッチ))。

## レビュー・修正ループ

`internal/store/workflow.go`。complete と同じトランザクションの中で次のジョブを作る。

1. produce(`auto_review=true`)が成功 → `review_status=pending`、review ジョブ(round 1)を作る。
   - 担当: `review_agent` か、既定の対応(claude→codex、codex→claude、agy→claude)。同じ担当になる場合は escalated。
   - `permission=read_only`、出力スキーマは `ReviewOutputSchema`(`{verdict, severity, issues[{id,title,detail}]}`、strict 形式)。
2. review が成功 → ワーカーが検証した `result_json.output` を読む。
   - approved → `review_status=approved`
   - blocked → escalated
   - changes_requested: round ≥ N なら escalated。前の round と同じ指摘(issue の id 集合、id が空なら title)なら escalated。それ以外は fix ジョブを作る(`review_status=changes_requested`)。
   - 出力が読めない → escalated
3. レーンなしの fix: 作成担当、`mode=resume`、最新の produce / fix の `agent_session_id` を再開する。セッションIDが無ければ、元の依頼を添えた `mode=new` にする。指示文は「指摘に対応し、元の依頼が求める形式で、完成した結果だけを答える(依頼に無ければ変更点の要約は付けない)」。レビューは fix の回答を元の依頼と照らすため。成功したら次の round の review を作る。
4. ワークフローの子ジョブが `dead` か `cancelled` になったら escalated。

review と fix のジョブは、ルートの `title`(一覧に出る1行の説明。任意)を引き継ぐ。

## ワーカー

1 回の試行の流れ(`internal/worker/worker.go`):

1. outbox を送り直し、ローカル設定ファイルの最新の `allowed_workdirs` を読み込んでから claim する。読み込みや検証に失敗した場合は claim せずログに理由を記録する。(実行先は、登録時に `target_worker` として決まっている。省かれたときは、サーバーが tokens.json の `workdirs` から1つに決める。)claim には `allowed_workdirs`(とシンボリックリンクを解決した形)を付け、サーバーはその中に `workdir` があるジョブだけを渡す(パスの文字列で比較)。
2. 最新の `allowed_workdirs` を再度読み込み、作業ディレクトリを確認する(プロセス起動直前にも再確認する。実行中のジョブは設定変更で中断しない): 絶対パスで、存在し、シンボリックリンクを解決した後で `allowed_workdirs` の中にあること。
3. `workspace_write` のときだけ、成果物ディレクトリ `<artifacts_dir>/<job_id>/attempt-<n>/` を作る。
4. セッションID: resume ならジョブの値。Claude の new ならワーカーが UUID を決める。Codex の new は出力の `thread.started` から読む。
   IDがあれば、セッションごとの排他ロック(`O_EXCL` のロックファイル)を取る。取れなければ `session_busy`。
5. アダプタがコマンドを組み立てる。危険なフラグが含まれていれば実行しない(`forbidden_flag`)。
6. 子プロセスを起動する。stdout と stderr はログディレクトリのファイルに書く。起動直後に `started=true` のハートビートを送り、以後は一定間隔で送る。409 が返ったら(取り消し、リース喪失)プロセスツリーを終了して結果を捨てる。
7. タイムアウトしたらプロセスツリーを終了する(Unix: プロセスグループに SIGKILL、Windows: `taskkill /T /F`)。
8. 判定: アダプタの `Parse` → 期待する成果物の存在 → 出力スキーマの検証。
9. 結果を outbox に書いてから送る。受理されたら、試行ディレクトリを `<job_id>/final/` に改名して公開し、outbox を消す。409 なら公開せずに破棄する。

### 成功の判定

| CLI | 条件 |
| --- | --- |
| Claude | 終了コード 0 **かつ** `is_error=false`(`subtype` だけでは判定しない) |
| Codex | 終了コード 0、`turn.completed` あり、`turn.failed` と `error` なし |
| 共通 | 期待した成果物があり、出力スキーマがあれば検証に通る |

### コマンド

権限はジョブの `permission` と `mode` だけから決める。プロンプトは先頭にワーカーの見出し行を付けるので、`-` で始まってフラグと誤解されることはない。

- Claude: `claude -p <prompt> --output-format json (--session-id <uuid> | --resume <id>) --permission-mode acceptEdits --allowedTools <list> --max-turns <n>`
  - read_only: 編集系ツール(Edit, Write, MultiEdit, NotebookEdit, Bash)と、代わりに編集しうるサブエージェントのツール(Agent, Task)を許可リストから外し、`--disallowedTools` にも渡す。
  - workspace_write: `--add-dir <成果物ディレクトリ>`。
  - 出力スキーマはプロンプトで指示し、ワーカーが検証する。
- Codex(プロンプトは標準入力):
  - new: `codex exec --json --sandbox <read-only|workspace-write> -C <workdir> -o <file> [--output-schema <f>] [--add-dir <dir>] -`
  - resume: `codex exec resume --json -o <file> -c sandbox_mode="<mode>" [--output-schema <f>] <SESSION_ID> -`(作業ディレクトリはプロセスのカレントディレクトリ)。codex-cli 0.166 の `exec resume` には `--sandbox`、`-C`、`--add-dir` が無いため。
- 禁止: `--dangerously-skip-permissions`、`--permission-mode bypassPermissions`、`--dangerously-bypass-approvals-and-sandbox`、`--full-auto`、`--yolo`、`danger-full-access`。設定の `extra_args` も読み込み時に検査する。

### エラーの分類(`error_class`)

| 値 | 意味 | 試行を消費 |
| --- | --- | --- |
| `nonzero_exit` | 終了コードが 0 以外 | する |
| `agent_error` | Claude の `is_error=true`、Codex の `turn.failed` / `error` | する |
| `bad_output` | CLI の出力が読めない | する |
| `timeout` | タイムアウトでプロセスツリーを終了した | する |
| `artifact_missing` | 期待した成果物が無い | する |
| `schema_invalid` | 出力スキーマの検証に失敗 | する |
| `forbidden_workdir`、`forbidden_flag`、`spawn_failed`、`build_failed`、`unsupported_agent`、`internal`、`worker_shutdown` | 設定や環境の問題 | する |
| `rate_limited` | 利用上限・レート制限。担当を一時停止する | しない |
| `rate_limit_exhausted` | 同じジョブの `rate_limited` が `MaxRateLimitRequeues` 回を超えた。担当は止めない | する |
| `session_busy` | 同じセッションが使用中。30秒後に再試行 | しない |
| `session_not_found` | resume が非ゼロ終了し、履歴なしのパターンに一致。レーンでは実行先が一致し連続2回なら履歴消失 | する |
| `lease_expired` | 回収処理が設定する | する |
| `dirty_overlap` | commit の印のあるジョブの変更が、開始時にすでにあった変更と同じハンクにあり、分けられない。コミットせずに `dead` にする | する(再試行しない) |
| `commit_failed` | commit の印のあるジョブで、作業ディレクトリが git のリポジトリでない、または git の操作に失敗した | する |
| `nothing_to_commit` | commit の印のあるジョブが成功したのに、コミットするファイルが無かった。上申が作られる | する(再試行しない) |
| `protected_path_modified` | `workspace_write` のジョブが、後でサンドボックスの外で実行されるファイル(CLI の設定・フック、git のフックなど)を変えた(block。ワーカーは claim を止める)、またはエージェントの規則(`AGENTS.md`、`CLAUDE.md`)を変えた(fail。ワーカーは claim を続ける)。再試行せずに `dead` にする([運用](operations.md#保護するファイルh-1)) | する(再試行しない) |
| `permission_denied` | Claude の結果 JSON が終了原因として API の HTTP 403 を示した場合(`subtype=success`、`is_error=true`、`api_error_status=403`)に `dead` にする。使用量の上限が同時に出ていれば `rate_limited` を優先する。ツール拒否の履歴は `details.permission_denials` に記録し、失敗分類には使わない | する(再試行しない) |
| `budget_exceeded` | ワークフローの予算を使い切った(上の「予算とキルスイッチ」)。サーバーが設定する | する(再試行しない) |

## 会話層を後から足すとき

会話層(メッセージング OSS や Muse との連携)は、このキューの「依頼する側」として、`POST /jobs`(`jobs:create` ならすぐに実行、`jobs:propose` だけなら承認待ち)と `GET /jobs/{id}` だけを使えば足りる形にしてある。完了の判定はキュー側に残す。Muse での実際のつなぎ方は [muse-integration.md](muse-integration.md)。

外部 MCP は別プロセスで、提案と詳細に加えて一覧 GET /jobs を使う。起動時と定期検査では GET /whoami の制限情報と GET /sessions、/events、/tokens の拒否を確認する。承認は独立した経路に限定し、結果はユーザーが専用 DB に登録した写しだけを返す。[運用手順](operations.md#mcp-ゲートウェイの運用)を参照。

## モデルの選択

対応表はサーバーの SQLite の `model_tiers` に置き、担当と tier を主キーにする。
GUI からの更新を再起動なしで反映し、ジョブと同じトランザクションで一貫した設定を読める。
ワーカーごとの表(`worker_model_tiers`、`PUT /workers/{name}/tiers`)も置ける。サーバーは claim の UPDATE で直接指定、
claim したワーカーの表、全体の表、CLI 既定の順に選び、今回の指定値を `resolved_model` に保存して返す。省略 tier は standard として検索する。
ワーカーの表に無い欄は全体の表を使うので、既存の全体の表がそのまま初期値になる。

ワーカーは起動時に1回、担当ごとのモデル一覧を集めて `PUT /workers/self/models` で報告し、サーバーは `worker_models` に保存する。
Claude は固定エイリアス(haiku / sonnet / opus / fable)、Codex は `models_cache.json`、agy は `agy models` の出力を使い、
読めなければ組み込み候補に戻す。一覧を取り直すにはワーカーを再起動する(更新ボタンは無い)。
一覧は画面の候補と「一覧に無い」注記にだけ使い、保存、claim、実行、権限は止めない。
再試行と resume でも取得時点の表を使う。実行中のジョブは変わらない。

review は判断を伴うので light だけ standard に上げ、それ以外はルートを引き継ぐ。
別ベンダーでも動くよう、review には直接指定を渡さない。fix は同じ担当のためルートの tier と直接指定を引き継ぐ。
ワーカーは両 CLI の新規・再開で解決値があるときだけ `--model` を加える。権限の決定には使わない。

## セッションレーン

移行 0005 で session_lanes（実行先と現在世代）、agent_sessions（CLI の履歴と世代）、session_events（追記専用）を追加する。既存ジョブの lane_id は NULL のまま。
claim は同一トランザクションで先着順と実行中の有無を調べ、現在世代の ID があれば resume、なければ new にする。バックオフ中も追い越せない。レビュー中は別の依頼を待たせ、fix は同じレーンの現在世代を使う。review は独立して実行する。切り替え中は read_only の引き継ぎジョブだけを渡す。
詳細は[設計書](session-management-design.md)を参照。
