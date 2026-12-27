# API 仕様

実装: `internal/api/api.go`。JSON over HTTP。認証は `Authorization: Bearer <token>`。

## スコープ

| スコープ | 許可される操作 | 想定する担当 |
| --- | --- | --- |
| `jobs:read` | `GET /sessions` と詳細・履歴、`GET /escalations` と `POST /escalations/{id}/resolve`(オーケストレーターと持ち主だけ)、`GET /killswitch`、`POST /killswitch`(入れるのはオーケストレーターと持ち主、解除は持ち主だけ)、`GET /jobs`、`GET /jobs/{id}`、`GET /jobs/{id}/events`、`GET /events`、`GET /agents`、`GET /models`、`GET /workers`、`GET /tokens`、`GET /whoami` | 人間、Muse |
| `jobs:create` | セッションの変更、`POST /jobs`(`queued`。`require_approval` で承認待ちにもできる) | 人間、自分の AI(Muse など) |
| `jobs:propose` | `POST /jobs`(常に `awaiting_approval`)。セッションの変更はできない | 承認を挟みたい依頼主 |
| `jobs:approve` | `POST /jobs/{id}/approve` | 人間、上限付きの代理承認者 |
| `jobs:cancel` | `POST /jobs/{id}/cancel` | 人間 |
| `models:write` | `PUT /models`、`PUT /workers/{name}/tiers` | 対応表を管理する人間 |
| `worker` | claim、heartbeat、complete、fail、`PUT /workers/self/models` | ワーカー |
| `tokens:write` | `POST /tokens`、`PUT /tokens/{name}/display-name`、`GET`・`PUT /notify`、`POST /notify/test`、push の印のあるジョブの承認、キルスイッチの解除 | 持ち主(reed)だけ。AI には付けない |

トークンファイルのトップレベルには `"version":1` が必須。版なし・未対応版・null・重複キー・同じ sha256 の別名登録は拒否する。[旧設定の移行手順](operations.md#トークン設定の移行)を参照。
`jobs:approve` には `approve_limits` または `"approve_unlimited":true` の片方だけが必須。無制限でも自己承認は禁止。
`tokens` には `name`、`sha256`、`scopes` と、任意の `display_name`、承認方針を書く(`examples/tokens.example.json`)。
知らないキー(廃止済みの `workdirs` など)や未知のスコープがあるとサーバーは起動しない。
一番上に `colors`(画面のバッジの色。名前 → `#rrggbb`)を書ける。
ワーカーの `lease_owner` はトークンの名前になる。ワーカーごとに別のトークンを発行する。
`"role":"orchestrator"` を付けたトークンはオーケストレーターになり、上申を読んで片付けられる。付けられるのは `jobs:read` を持つ mcp でないトークンだけ([ADR-0015](adr/0015-orchestrator-and-escalations.md))。

### MCP 上流トークン

参加者ごとに別の名前を使い、トークンの設定に `"profile":"mcp"` と正の整数の `max_pending` (例 5) を指定する。スコープは `jobs:read` と `jobs:propose` の2つだけ。`system` と `muse` は上流名に使えない。ファイル内の重複キーや sha256 の重複も起動時に拒否する。

- 認証付き API は `GET /whoami`、`POST /jobs`、`GET /jobs`、`GET /jobs/{id}` のみ許可し、イベント・セッションなどは 403。`whoami` は名前とスコープに加え、設定した上限 `max_pending` と `"restriction":{"profile":"mcp","version":1}` を返す。
- 登録には `kind=produce` と `mode=new` が必須。`session`、`agent_session_id`、`model`、`review_agent`、`output_schema` は指定不可。常に承認待ち、`auto_review=false`。登録者の承認待ちが上限に達すると新規登録は 429。
- 自分が登録したルートとその子のみを一覧の件数制限前に選ぶ。範囲外の詳細は 404。通常の `muse` からは MCP として登録したルートと子をジョブとイベントの両方で除外する。
- 登録・再送・一覧・詳細では `id, title, state, review_status, kind, agent, permission, tier, root_id, parent_id, created_at, started_at, finished_at` と、該当時の `approved_at`、`approval_basis` (manual / auto)、`error_class` (固定コード) だけを返す。

## エラー

```json
{"error": "lease_mismatch", "message": "..."}
```

| コード | `error` | 意味 |
| --- | --- | --- |
| 400 | `bad_request` / `validation` | JSON が不正、未知のフィールド、入力の検証に失敗 |
| 401 | `unauthorized` | トークンが無い・不正 |
| 403 | `forbidden` | スコープが足りない |
| 404 | `not_found` | ジョブが無い |
| 409 | `lease_mismatch` | リースを持つ試行ではない、またはリースの期限切れ |
| 409 | `invalid_state` | 今の状態ではできない操作(例: 終了したジョブの取り消し) |

## エンドポイント

### `GET /healthz`(認証なし)
`{"status":"ok"}`

### `GET /ui/`(認証なし)、`GET /`(`/ui/` へリダイレクト)
ブラウザ画面(HTML / JS / CSS をバイナリに埋め込み)。ページ自体はデータを持たず、
画面で入力したトークンで下の API を呼ぶ(一覧と詳細は `GET`、承認と取り消しは `POST /jobs/{id}/approve`・`cancel`、登録は `POST /jobs`)。詳細は [operations.md](operations.md#ブラウザで確認する) と [ADR-0006](adr/0006-browser-ui.md)。

### `POST /jobs`

任意の `project` は `^[a-z0-9][a-z0-9._-]{0,63}$`。レーンではレーン名の project を継承し、不一致は 400。review / fix はルートから継承する。MCP の提案には指定できない。`GET /jobs?project=NAME` と `ajq job list --project NAME` で絞れる。

`ajq job submit -f FILE --project NAME` はセッションのレーンを指定する。role の既定は main。レーンを使わずに分類するには、ジョブ JSON のトップレベルに `"project":"NAME"` を書き、session と --project を省く。
```json
{
  "idempotency_key": "必須。最大200文字",
  "title": "任意。何をするジョブかを1行で(最大200文字、改行不可)",
  "tier": "standard",
  "model": null,
  "target_worker": "任意。このワーカーだけが実行する(worker スコープのトークン名。GET /workers)",
  "kind": "produce",
  "agent": "claude",
  "review_agent": "codex",
  "mode": "new",
  "agent_session_id": "mode=resume のとき必須",
  "permission": "read_only | workspace_write",
  "workdir": "ワーカー上の絶対パス",
  "prompt": "指示本文",
  "output_schema": {"type": "object"},
  "expected_artifacts": ["report.md", "data/out.json"],
  "max_attempts": 3,
  "auto_review": true,
  "max_review_rounds": 2,
  "require_approval": false,
  "ops": ["push"]
}
```
- `title` は前後の空白を除いて保存する。レビューと修正の子ジョブは、ルートの `title` を引き継ぐ。無ければ画面がプロンプトの先頭から見出しを作る。
- `target_worker` を指定すると、その名前のワーカーだけが claim する。
  worker スコープを持つトークンの名前でなければ 400(`validation`)。タイプミスでジョブが永久に待つのを防ぐため。
- `agent_session_id` はジョブ登録・ワーカー報告とも、指定する場合は `^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$` に限ります。
- `target_worker` は、worker スコープのトークンが2つ以上登録されていて既存レーンから補完できないときは原則必須。省くと 400(`validation`)で、メッセージに候補(`表示名 (名前)`)が並ぶ。
  ワーカーが1つだけなら省いてよく、サーバーがそのワーカーを入れる。1つも無ければ 400。
  `mode=resume` で省いたときは、同じ `agent_session_id` を前に実行したワーカーを入れる(台数によらない)。
  返す Job の `target_worker` に、決まった実行先が入る。
  `workdir` をそのワーカーが実行してよいかは、サーバーでは確かめない。ワーカーの設定の `allowed_workdirs` の外なら、そのワーカーは claim しない(ジョブは待ち続ける)。
  指定したワーカーがその `agent` を持っていない(設定の `agents` に無い)と、ジョブは進まない。
- `kind` は `produce` だけ受け付ける(`review` と `fix` はワークフローが作る)。
- `max_review_rounds` は 1〜10 で、既定は 2。自動レビューが有効で claim 予算が設定されている場合、2 回を超える 1 回につきワークフローの上限に 2 claim を足す。
- 他人の CLI セッションを続けるジョブは、`queued` ではなく `awaiting_approval` になる(承認されれば実行する)。対象は、`mode=resume` で所有者が自分でない、または所有者が記録されていないセッションと、他人が作ったレーンへのジョブ(`session` 指定、またはレーンのセッションIDを指す resume)。持ち主(tokens:write、または上限なしの jobs:approve)は例外で、そのまま `queued` になる。自分のセッションとレーン、ワークフローが作る fix は今までどおり承認なし。
  セッションの所有者は、そのセッションを始めた主体として記録し、変わらない。mode=new のジョブなら登録者(review はルートジョブの登録者)、レーンのジョブならレーンの作成者。resume で CLI が新しいIDを返したときは、再開したセッションの所有者を引き継ぐ。resume で使っただけでは所有者にならない。
- `ops` は任意の構造化した印で、`"push"`、`"commit"`、`"network"` がある。push と commit、push と network は同時に付けられない(push は network を含む)。
- `"network"`([ADR-0019](adr/0019-network-mark.md))。ネットワークを開くのは、network か push の印のあるジョブだけ。
  - Codex は `workspace_write` のときだけ(`-c sandbox_workspace_write.network_access=true`)。Claude は `WebFetch`・`WebSearch` を許可する(印が無ければ拒否)。agy と MCP の提案では指定できない(400)。
  - network の印だけでは承認待ちにならない。git と gh の認証は渡さない(push の印のジョブだけに渡す)。
- `"commit"`([ADR-0017](adr/0017-worker-commits.md)):`permission=workspace_write` のジョブだけ。実行が成功したら、ワーカーがそのジョブで変わったファイル(作業ディレクトリの中)だけをコミットし、結果の `commit` に `sha` と `paths` を入れる。
  - 開始時にすでに変更があったファイル(ステージ済みを含む)は、エージェントが答えの最後の `AJQ-COMMIT:` 行で `include` に入れたものだけを一緒にコミットし、ほかは残す。残したファイルでも、ジョブが変えたハンクだけはコミットする。ジョブの変更と既存の変更が同じハンクで分けられないときだけ、コミットせずに `dirty_overlap` で失敗する(再試行しない。上申が作られる)。結果の `commit` は `{sha, paths, mode, included_existing, left_existing: [{path, reason}]}`([ADR-0017](adr/0017-worker-commits.md))。
  - 作業ディレクトリが git のリポジトリでなければ `commit_failed` で失敗する。
  - 成功してもコミットするファイルが無ければ `nothing_to_commit` で失敗する(再試行しない)。再試行では、最初の試行の開始時の状態を使うので、前の試行が残した変更もコミットされる。
- `"push"`([ADR-0016](adr/0016-push-jobs.md))。push の印のあるジョブは:
  - `permission=workspace_write` と `agent` が `claude` か `codex` でなければ 400。MCP の提案では指定できない。
  - 登録者によらず必ず `awaiting_approval` になり、`auto_review=false` になる。承認できるのは持ち主(`tokens:write`)だけ。それ以外の承認は 403。持ち主が自分で積んだ push のジョブは、持ち主自身が承認できる(自分のジョブを承認できない規則の、唯一の例外)。
  - ワーカーは、そのジョブにだけ push の権限を足す(Claude は `--allowedTools` に `Bash(git push:*)`、`Bash(git tag:*)`、`Bash(gh release:*)`。Codex は `-c sandbox_workspace_write.network_access=true`)。
  - 返す Job の `ops` は、印が無ければ `[]`。CLI では `ajq job submit --push`(commit の印は `--commit`)。
- `expected_artifacts` は成果物ディレクトリからの相対パス(`/` 区切り、`..` 不可)。
- 応答: 新規なら 201、同じ登録者・同じ `idempotency_key`・同じ登録内容なら既存ジョブを 200 で返す。内容が異なる場合と移行前のジョブで元の入力を照合できない場合は 409。別の登録者のキーとは競合しない。

### `GET /jobs?state=&root_id=&created_by=&limit=&include_reviews=`
`{"jobs": [Job...]}`。新しい順。`limit` の既定は 100、最大 1000。
- `created_by` は登録元のトークン名との完全一致で絞ります。他の条件と組み合わせられます。CLI は `ajq job list --created-by muse`。
- `include_reviews=true` の場合は、レビュー以外の最新 `limit` 件を選び、その各ジョブを `parent_id` で参照するレビューを追加します。追加のレビューにも `created_by` を適用します。件数制限とその他の絞り込みは、追加のレビューには適用しません。省略時は従来どおり全種別を数えます。

### `GET /jobs/{id}`
Job。通常の応答にはルートと配下のジョブを合算した `budget_usage` が付きます。同じワークフローのどのジョブからも同じ範囲の使用量を参照できます。

- `runtime_ms` は全試行の累計実行時間(ミリ秒)です。実行中の試行は取得時点までを含みます。
- `claims` は予算に計上される claim 回数です。
- `same_cause` はエラー分類ごとの失敗ジョブ数です。同じジョブの再試行は分類ごとに 1 件として数え、該当がなければ `{}` を返します。

`rate_limited` と `session_busy` の再キューは `claims` と `same_cause` の集計から除外します。MCP プロファイルには既定の制限応答を返します。

### `GET /jobs/{id}/events`
`{"events": [{"id","job_id","at","type","from_state","to_state","attempt","actor","detail"}]}`

### `GET /events?after=&type=&limit=`
`jobs:read` が必要です。全ジョブのイベントを `id` の昇順で返します。応答形式は `GET /jobs/{id}/events` と共通で、該当なしなら `{"events":[]}` を返します。

- `after` は除外境界です。指定したイベント ID より大きい ID を返します。省略時は 0 です。差分を読むには最後に受け取ったイベントの ID を次の `after` に指定します。
- `type` はカンマ区切りのイベント種別で、指定したいずれかの種別に完全一致するイベントを返します。省略時は全種別です。
- `limit` の既定は 100 件です。1000 より大きい値は 1000 に丸めます。絞り込んだ後で件数を制限します。
- `after` に負の値、`limit` に 0 以下の値、またはいずれかに整数として読めない値を指定すると 400 (`validation`) を返します。

CLI 例は `ajq job events --all --after 42 --type created,approved,cancelled --limit 50`。

### `POST /jobs/claim`(worker)
```json
{"agents": ["claude", "codex"], "workdirs": ["/home/me/ajq/work", "/data/ajq/work"], "allowed_workdirs": ["/home/me/ajq/work"]}
```
200 で Job(`state=running`、`attempt`、`lease_until`)、ジョブが無ければ 204。

- `workdirs`(任意): ワーカーの `allowed_workdirs`。渡すと、`workdir` がこのどれかの中にあるジョブだけを渡す。外れたジョブは `queued` のまま残り、ほかのワーカーが claim できる。
  比較はパスの文字列だけで行う(サーバーからワーカーのディスクは見えない)。`C:\` や `\\server\share` で始まる Windows のパスは大文字小文字と `\`/`/` を区別せず、`/` で始まるパスは区別する。種類の違うパス同士は一致しない。シンボリックリンクの解決は、実行前にワーカーが行う。
- 省くと、今までどおり絞り込まない(古いワーカー向け)。
- `allowed_workdirs`(任意): ワーカーの設定ファイルの `allowed_workdirs` そのもの(`workdirs` はシンボリックリンクを解決した形も含む)。claim には影響せず、`GET /workers` で人に見せるためだけに使う。省いたワーカーは `workdirs` を報告したものとみなす。
- `permissions`(任意): `read_only` / `workspace_write` のうち、受け取ってよいもの。渡すと、その permission のジョブだけを渡す(ほかは `queued` のまま)。書き込みの枠が埋まったワーカーは `["read_only"]` を送る。知らない値は 400。省くと絞り込まない。レーンの順序とセッションの排他は絞り込みの前に効くので、レーンの先頭が別の permission なら、そのレーンの後ろのジョブは渡さない。
- 古いサーバーは知らない項目を 400 で拒むので、サーバーを先に更新する。

### `POST /jobs/{id}/heartbeat`(worker)
```json
{"attempt": 1, "started": true, "agent_session_id": "..."}
```
リースを延長する。`started=true` の最初の1回で `started_at` を記録する。409 なら、ワーカーは実行を止める。

### `POST /jobs/{id}/complete`(worker)
```json
{"attempt": 1, "agent_session_id": "...", "result": {
  "text": "エージェントの最終メッセージ",
  "output": {"出力スキーマがあるとき、検証済みの JSON"},
  "artifacts": [{"path": "report.md", "bytes": 123, "sha256": "..."}],
  "artifact_dir": "<artifacts_dir>/<job_id>/final",
  "exit_code": 0,
  "agent": {"CLI ごとの付加情報"},
  "agent_session_id": "...",
  "log_dir": "..."
}}
```
同じ試行からの再送は 200(冪等)。

### `POST /jobs/{id}/fail`(worker)
```json
{"attempt": 1, "error_class": "nonzero_exit", "error_message": "...", "retry_after_seconds": 0, "result": {}}
```
`rate_limited` の休止時間は、サーバーのバックオフと、ワーカーが任意で送る `retry_after_seconds` のうち長い方です。
`error_class` の一覧は [design.md](design.md#エラーの分類error_class)。

### `POST /jobs/{id}/approve`、`POST /jobs/{id}/cancel`
CLI では `ajq job approve ID --basis auto:rule --reason "確認理由"` と指定できる。フラグなしなら本文を送らない。

どちらも変更後の Job を返す。`cancel` は本文なし。`approve` は次のような本文を任意で受け取る。

```json
{"basis":"auto:readonly-v1","reason":"公開資料の要約のみ"}
```

- `basis` は `manual`(省略時)または `auto:<規則名>`。`reason` の既定値は空文字列。各 500 文字以内。本文なしでも `approved` イベントの `detail` に両方を記録する。
- 自分が登録したジョブ(`created_by` と承認者のトークン名が一致)の承認は常に 403。
- 代理承認用のトークンには tokens.json で次のように上限を設定する。

```json
{"name":"delegate","sha256":"<64桁のハッシュ>","scopes":["jobs:read","jobs:approve"],
 "approve_limits":{"requesters":["mcp-chatgpt"],"permissions":["read_only"],"require_reason":true,
   "destinations":{"mcp-chatgpt":[{"target_worker":"win-worker","workdir":"/work/docs"}]},
   "agents":["claude","codex"],"tiers":["standard"],"max_attempts":3}}
```

`approve_limits` がある場合、`jobs:read` と `jobs:approve` 以外のスコープがあれば起動しない。
`created_by` が `requesters` にあり、かつ `permission` が `permissions` にある場合のみ承認できる。範囲外は 403。上の各リストと配置は必須で、空配列は不可。各依頼主の `destinations` のいずれかの組に、経路決定後のワーカー名と作業場所が完全一致する必要がある。
担当は claude / codex / agy、tier は light / standard / deep (ジョブの省略時は standard)から選ぶ。代理承認の範囲は MCP 参加者の read_only だけ(ADR-0012)なので、`permissions` は `["read_only"]` だけ、`requesters` は `profile: "mcp"` のトークン名だけを受け付け、それ以外は起動時(と `POST /tokens`)に拒否する。承認時にもジョブが MCP 由来の read_only であることを再検査する。試行回数の上限は 1〜20。produce、new、セッション・レーン・モデル上書きなし、auto_review=false に限る。
登録時にその依頼主の代理承認設定があれば、候補者名を `created.detail.eligible_delegates` に記録する。空なら手動承認のみ。候補者であっても承認時の方針を再検査する。記録がない過去の提案には現行の方針を適用する。
代理承認では `basis` に `auto:` と英数字で始まる規則名(半角英数字・ピリオド・ハイフン・下線)が必要。manual、本文なし、空白だけの理由は 400。
`require_reason` が true のとき理由の省略、空文字列、空白だけの理由は 400。

### `GET /workers`
```json
{"workers": [
  {"name": "ubuntu-worker", "display_name": "Server", "online": false, "agents": []},
  {"name": "win-worker", "display_name": "PC", "online": true,
   "last_seen": "2026-12-21T12:40:05Z", "agents": ["claude", "codex"],
   "allowed_workdirs": ["C:\\ajq\\work"]}
]}
```
worker スコープを持つトークンの一覧(名前順)。`display_name` は tokens.json の `display_name`、無ければ `name`。
`last_seen` はそのワーカーが最後に claim(仕事の問い合わせ)かハートビートを送った時刻、`agents` は最後の claim で名乗った担当、`online` は `last_seen` が 2 分以内かどうか。
この3つはサーバーのメモリにだけあり、サーバーを再起動すると、各ワーカーが次に問い合わせるまで空になる。
`allowed_workdirs` はワーカーが最後の claim で報告した、設定ファイルの値(報告が無ければ項目ごと無い)。表示用で、変える API は無い(各マシンの設定ファイルで変える)。
ブラウザ画面は、担当を「Claude@PC」(担当@表示名)の形で出すのに使う。`jobs:read` が要る。
各ワーカーには `tiers`(そのワーカー専用の対応表。無ければ `{}`)と、報告があれば `models`(下の `PUT /workers/self/models` で届いた一覧)も付く。
`models` は SQLite に保存するので、サーバーを再起動しても、ワーカーが次に報告するまで前の一覧が残る。

### `PUT /workers/self/models`(worker)
ワーカーが起動時に集めたモデル一覧を、認証したワーカー自身の名前で保存する。204 を返す。
```json
{"agents": {
  "codex":  {"source": "cache", "fetched_at": "2026-12-24T03:00:00Z",
             "models": [{"id": "gpt-6.3-astra", "display_name": "GPT-6.3 Astra"}]},
  "agy":    {"source": "builtin", "models": [{"id": "gemini-helium-pro"}], "error": "agy models: exit status 1"},
  "claude": {"source": "static", "models": [{"id": "sonnet"}]}
}}
```
本文はそのワーカーの完全な一覧として扱い、本文に無い担当の行は消す。`source` は static / cache / command / builtin(取得に失敗して組み込み候補に戻した)。
ID は対応表と同じモデル名の規則、`display_name` は 128 文字まで、`error` は 500 文字まで(制御文字は不可)、1担当 200 件まで。不正なら 400。
一覧は画面の候補と注記にだけ使い、claim の振り分けや権限には使わない。

### `PUT /workers/{name}/tiers`(models:write)
そのワーカー専用の対応表を置き換え、保存した表を返す。形式と検証は `PUT /models` と同じ。`{}` で専用の表を消し、全体の表に戻す。
worker スコープのトークン名でなければ 404。一覧に無いモデルも保存できる。

### `GET /tokens`

`jobs:read` が要る。リクエストボディは不要。登録済みのトークンの一覧(名前順)を返す。

```http
GET /tokens
```

応答例:
```json
{"tokens": [
  {"name": "muse", "display_name": "muse", "scopes": ["jobs:propose", "jobs:read"], "worker": false},
  {"name": "win-worker", "display_name": "PC", "scopes": ["worker"], "worker": true, "color": "#0369a1"}
]}
```

`display_name` は指定が無ければ `name`。スコープは名前順。`worker` は worker スコープを持つかどうか。
`color` は tokens.json の `colors` にその名前の指定があるときだけ返す。
トークンの値と sha256 は一切返さない。

### `POST /tokens`

`tokens:write` が要る。新しいトークンを作り、tokens.json に足す。ブラウザ画面の「新しいトークンを発行」が使う。

```json
{"name": "phone", "display_name": "スマホ", "scopes": ["jobs:read", "jobs:approve"], "approve_unlimited": true, "color": "#5b6ee1"}
```

- 承認方針は起動時と同じ検証を行う。画面の無制限承認チェックは `approve_unlimited:true` を指定する。代理承認は設定ファイルまたは API で上限を指定する。
- `name` は必須(英数字で始まる英数字と `.` `_` `-`、64 文字まで)。`display_name`(32 文字まで、1行)と `color`(`#rrggbb`)は省略できる。`scopes` は1つ以上の既知のスコープ。
- 応答は `201` と `{"token": "ajq_...", "info": {GET /tokens の1件と同じ形}}`。`Cache-Control: no-store` を付ける。
- **トークンの値が返るのはこの応答の1回だけ。** サーバーは sha256 だけを tokens.json に書き、値はどこにも残さない(ログにも出さない。ログには名前・スコープ・発行した人だけを書く)。
- サーバーは書く直前に tokens.json を読み直し、新しい項目(と `colors`)を足して、一時ファイルから置き換える。手で足した有効な項目は残る。未知のキーがあれば更新に失敗する。新しいトークンは再起動なしですぐ使える。
- 同じ名前があれば `409`(`exists`)、入力が不正なら `400`(`validation`)。

### `PUT /tokens/{name}/display-name`

`tokens:write` が要る。URL の `name` は既存トークンの内部識別子。

```json
{"display_name": "Claude@Server"}
```

表示名は前後の空白を除き32文字まで。改行、制御文字、双方向制御文字は不可。空文字で内部識別子を表示する。表示名の重複は許可する。内部識別子で認証・参照するため、表示名でトークンを指定することはできない。

成功時は `200` と `{"name":"Claude"}`。不正入力は `400`、未登録の名前は `404`、保存失敗は `500`。保存後にメモリを更新し、再起動は不要。トークン値、ハッシュ、権限、色、内部識別子、既存ジョブの参照は維持する。

### `GET /notify`、`PUT /notify`、`POST /notify/test`(tokens:write)

Discord / Slack の Webhook 通知の設定([ADR-0018](adr/0018-webhook-notifications.md))。サーバーに設定ファイルが無い構成では 404。

- `GET /notify`:`{"kind": "discord", "configured": true, "url_hint": "https://discord.com/…abcd", "ui_url": "https://.../ui/"}`。URL そのものは返さない。
- `PUT /notify`:`{"kind": "discord" | "slack", "url": "https://...", "ui_url": "任意。通知のリンクに使う画面の URL"}`。`{"kind": "", "url": ""}` で止める。URL の形が違えば 400。止めた状態から有効にしたときは、その時点で溜まっている通知を送らない。
- `POST /notify/test`:テストの通知を送る。成功は 204、止まっていれば 409、送り先が失敗を返せば 502(URL はメッセージに入らない)。

### `GET /agents`
ワーカーがモデル一覧を報告したエージェントと、利用上限の記録があるエージェントを、名前順に重複なく返します。
利用上限の記録がないエージェントは稼働可として扱い、`paused_until` と `reason` を省略します。
この場合、`consecutive_limits` は 0、`updated_at` はそのエージェントの最新のモデル一覧報告時刻です。
利用上限による停止の期限が過ぎると、`paused_until` と `reason` を省略します。ジョブが成功すると `reason` を消去し、`consecutive_limits` を 0 に戻します。利用上限の記録がある場合、`updated_at` は最後に利用上限による停止を記録した時刻です。

停止理由には MCP ジョブの出力が含まれる可能性があり、由来を区別できないため、muse には全エージェントの `reason` を省略します。
`{"agents": [{"agent","paused_until","reason","consecutive_limits","updated_at"}]}`

### `GET /whoami`
`{"name": "reed", "scopes": ["jobs:approve", "jobs:cancel", "jobs:create", "jobs:read"], "colors": {"reed": "#3f6fd8"}}`(スコープは名前順)。
`colors` は tokens.json の `colors`(バッジの色。名前 → `#rrggbb`。無ければ `{}`)。
オーケストレーターのトークンには `"role": "orchestrator"` が付く。
ブラウザ画面が、出すボタンを決めるために使う。権限の判定は、各操作のときにサーバーが行う。

### `GET /escalations?state=&forwarded=&after=&limit=`(オーケストレーターと持ち主)

キューが自分では決められないことの一覧(ID 順)。`state` は `open` か `resolved`、`forwarded` は `true` か `false`、`after` はこの ID より後、`limit` は 1〜1000(既定 100)。
それ以外のトークンは 403。

```json
{"escalations": [{"id": 3, "job_id": "...", "reason": "rate_limited",
  "detail": {"agent": "claude", "paused_until": "2026-12-26T21:00:00Z"},
  "forwarded": false, "state": "open", "created_at": "..."}]}
```

| `reason` | 当たるとき | `detail` |
| --- | --- | --- |
| エラーの種類(`nonzero_exit` など) | ジョブが dead になった | `agent`、`error_class`、`attempt` |
| `lease_expired` | リース切れで dead になった | 同上 |
| `rate_limited` | CLI が使用量の上限を返した | `agent`、`paused_until` |
| `project_idle` | プロジェクトの全ジョブが終了した。上申の `project` に名前が入り、`job_id` は空文字列 | `project`、`last_job`、前回以降の `succeeded`・`dead`・`cancelled` の件数、`round` |
| `kill_switch` | キルスイッチを入れた(キュー全体、`job_id` は空文字列) | `changed_by` |
| `review_escalated` | ワークフローが要判断になった(ルートジョブ) | なし |
| `budget_exceeded` | ワークフローの予算を使い切り、キューがジョブを止めた(ルートジョブ。[設計](design.md#予算とキルスイッチ)) | `limit`(`runtime`・`claims`・`same_cause`)、`used`、`max`(実行時間は秒)、`agent`、`same_cause` では `error_class` |

`detail` に自由文は入らない。同じジョブ・同じ理由で開いている上申があれば、新しくは作らない。
エラーの種類には `permission_denied`(Claude の実行が API の権限エラーで終了した。再試行しない)と `budget_exceeded` も入る。

### `POST /escalations/{id}/resolve`(オーケストレーターと持ち主)

`{"action": "close" | "forward", "note": "500 字以内(任意)"}`。`close` は片付け(`state=resolved`)、`forward` はユーザーに渡す(開いたまま `forwarded=true`)。
`project_idle` を close するときだけ `outcome` が必須。`next` は同じプロジェクトに未終了のジョブが必要(なければ 409)、`done` は次の登録まで完了扱い。応答にも outcome が残る。人に渡す場合は `{"action":"forward"}`。ほかの組み合わせは 400。

解決済みは 409、無い ID は 404。CLI: `ajq escalation list` と `ajq escalation resolve ID --action close|forward [--outcome next|done] [--note TEXT]`。

### `GET /killswitch`(jobs:read)、`POST /killswitch`

キュー全体の緊急停止([設計](design.md#予算とキルスイッチ))。応答はどちらも `{"engaged": true, "changed_by": "muse", "changed_at": "..."}`(一度も操作していなければ `{"engaged": false}`)。

`POST` の本文は `{"engaged": true | false}`。入れる(`true`)のはオーケストレーターと持ち主(`tokens:write`)、解除する(`false`)のは持ち主だけ。それ以外は 403、`engaged` が無ければ 400。入れると実行中のジョブをすべて取り消し、解除するまで claim は 204 を返す。キュー中のジョブはそのまま残る。解除状態から投入するたびに、実行中のジョブがなくても `kill_switch` 上申を 1 件作り、設定済みの持ち主の Webhook に通知する。

## Job の表現

`internal/store/types.go` の `Job` の JSON タグのとおり。時刻は RFC 3339(UTC)。

## モデル指定と対応表

`POST /jobs` の `tier` は light / standard / deep。省略・null は standard 相当、空文字などの不正値は 400。
`model` は任意の直接指定で tier より優先する。省略・null・空文字は指定なし。
モデル名は英数字で始まる最大 256 文字の ASCII 英数字と `._:/+@[]-`。提供状況は CLI が判定する。
`ajq job submit -f job.json --tier light` のように指定でき、`--tier` と `--model` はファイルの同名項目を上書きする。

`GET /models` は現在の表を返す。`PUT /models` は同じ形式の JSON で全体を置換し、保存した表を返す。
担当は claude / codex / agy のみ。未指定の組は CLI 既定、空の表 `{}` で全解除。不正な担当・tier・モデル名は 400。

```json
{"claude":{"light":"haiku","standard":"sonnet","deep":"opus"}}
```

claim の時点で、`model`(直接指定)→ claim したワーカーの専用の表(`PUT /workers/{name}/tiers`)→ 全体の表 → CLI 既定、の順に解決する。
専用の表に無い組は全体の表を使うので、専用の表を作っていないワーカーは今までどおり全体の表で動く(既存の全体の表がそのまま初期値になる)。

Job の `resolved_model` は直近の claim で解決した指定値。CLI 既定なら省略する。
`result_json.model` の出所は `model_source` で示す。`cli` は CLI 報告値、`resolved` は指定値。
Claude の modelUsage が複数で主モデルを特定できない場合も指定値に戻す。どちらもなければ両項目を省略する。
失敗時にワーカーが結果を送った場合は失敗イベントの result に入る。

## セッション管理

`POST /jobs` に `"session":{"project":"video-x","role":"editor","charter":"公開前に確認する"}` を追加できる。初回は実行先を指定し、以降は workdir と target_worker を省略できる。mode=resume や agent_session_id との併用は 400。実行先違いは 400 lane_mismatch、閉鎖済みは 409 lane_closed。Job は該当時に lane_id、generation_id、lane_op、session_preamble を含む。`GET /jobs?lane_id=ID` で検索できる。

| 操作 | 内容 |
| --- | --- |
| GET /sessions?project=P&state=active | sessions 配列。現在世代、待機数、実行数、オンライン状態 |
| GET /sessions/{id}、GET /sessions/{id}/events | 全世代と引き継ぎ書、または events 配列 |
| POST /sessions | project、agent、role、target_worker、workdir、charter、policy。既存履歴は adopt_session_id で取り込める。新規 201、同内容 200、競合 409 |
| PUT /sessions/{id} | charter と policy の更新。policy 内の省略項目は既定値 |
| POST /sessions/{id}/rotate | `{"detail":"方針変更","handoff":"agent"}`。空白だけの detail は不可。detail は必須。digest も選べる。移設には target_worker / workdir を指定 |
| POST /sessions/{id}/unblock | `{"action":"retry","detail":"履歴を復旧"}`。detail は必須。retry は同じ世代で再試行し、rotate は必ず digest で切り替える |
| POST /sessions/{id}/close | 待ちがあれば 409。状態に合わない操作も 409 invalid_state |

憲章はジョブの承認対象外で、実行時(claim)に最新の内容を新規セッションの前文に適用する。承認済みの待機ジョブにも変更が反映される。切り替え理由の自由記述は記録に残し、引き継ぎジョブと新世代のプロンプトには理由コードだけを渡す。手動操作のコードは manual に固定する。

引き継ぎジョブの冪等キーが競合すると、レーンは blocked になり、理由に handoff_conflict を記録する。閉鎖済みレーンや旧世代の ID を明示した resume はレーン外で実行する。

閲覧は jobs:read、変更(POST /sessions、PUT、rotate、unblock、close)は jobs:create が必要で、jobs:propose だけでは 403。既存レーンの変更は、レーンの作成者(created_by)か、持ち主(tokens:write、または上限なしの jobs:approve)に限る。それ以外は 403。adopt_session_id で取り込めるのは、自分が所有者のセッションだけ(持ち主は除く。所有者の決め方は `POST /jobs` を参照)。resume で使っただけでは所有者にならない。所有者が記録されていないセッションは、持ち主しか取り込めない。他人のセッションは、存在しないセッションと同じ 400 になる。閲覧権限がない場合のレーン変更応答は id と state のみ。切り替えと解除の理由および実行者はイベントに残る。
claim で `"features":["session_lanes"]` を送るワーカーだけにレーンのジョブを渡す。complete / fail の result に session_signal と usage を指定できる。履歴が見つからない再開失敗は session_not_found。各項目の形式は[設計書 §4](session-management-design.md)を参照。

## 外部 MCP の入口

別プロセスの `POST /mcp` は MCP 2025-11-25 の JSON-RPC を OAuth Bearer で受け付けます。認可コードと PKCE S256 を使用し、resource は public_url の /mcp です。発見用の GET は /.well-known/oauth-protected-resource (末尾 /mcp も可) と /.well-known/oauth-authorization-server です。認可は GET/POST /oauth/authorize、交換・更新は POST /oauth/token、DCR 有効時の登録は POST /oauth/register です。

- `ajq.jobs.read` で ajq_list_workspaces、ajq_list_jobs、ajq_get_job を使えます。参加者の範囲外の詳細は not_found です。生の結果やイベントは返しません。published=true のときだけユーザーが公開した写しを result.text と result.truncated で返します(上限8,000文字)。
- `ajq.jobs.propose` の ajq_create_job は承認待ちを作ります。承認、公開、接続コード発行、失効は MCP ツールに含みません。[管理手順](operations.md#mcp-ゲートウェイの運用)を参照してください。
