# API 仕様

実装: `internal/api/api.go`。JSON over HTTP。認証は `Authorization: Bearer <token>`。

## スコープ

| スコープ | 許可される操作 | 想定する担当 |
| --- | --- | --- |
| `jobs:read` | `GET /jobs`、`GET /jobs/{id}`、`GET /jobs/{id}/events`、`GET /agents`、`GET /workers`、`GET /whoami` | 人間、Muse |
| `jobs:create` | `POST /jobs`(`queued`。`require_approval` で承認待ちにもできる) | 人間、自分の AI(Muse など) |
| `jobs:propose` | `POST /jobs`(常に `awaiting_approval`) | 承認を挟みたい依頼主 |
| `jobs:approve` | `POST /jobs/{id}/approve` | 人間 |
| `jobs:cancel` | `POST /jobs/{id}/cancel` | 人間 |
| `worker` | claim、heartbeat、complete、fail | ワーカー |
| `admin` | `PUT /workers/{name}`(tokens.json のワーカー設定を変える) | 管理する人間だけ |

トークンファイルには、名前・SHA-256 ハッシュ・スコープ(ワーカーには表示名と `workdirs` も)だけを書く(`examples/tokens.example.json`)。
`admin` は `jobs:read` を含まない。画面から使うには両方を付ける。
ワーカーの `lease_owner` はトークンの名前になる。ワーカーごとに別のトークンを発行する。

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
```json
{
  "idempotency_key": "必須。最大200文字",
  "title": "任意。何をするジョブかを1行で(最大200文字、改行不可)",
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
  "require_approval": false
}
```
- `title` は前後の空白を除いて保存する。レビューと修正の子ジョブは、ルートの `title` を引き継ぐ。無ければ画面がプロンプトの先頭から見出しを作る。
- `target_worker` を指定すると、その名前のワーカーだけが claim する。
  worker スコープを持つトークンの名前でなければ 400(`validation`)。タイプミスでジョブが永久に待つのを防ぐため。
  そのワーカーの tokens.json に `workdirs` があり、`workdir` がその中に無ければ 400。
- `target_worker` を省くと、サーバーが入れる。`mode=resume` なら、同じ `agent_session_id` を前に実行したワーカー。
  それ以外は、tokens.json の `workdirs` に `workdir` を含むただ1つのワーカー。2つ以上なら 400、どれにも無ければ 400。
  ただし、`workdirs` を書いていないワーカーがあれば、どれにも当てはまらないジョブは実行先なしで受け付ける(今までどおり、`agent` を持つどのワーカーでも claim できる)。
  返す Job の `target_worker` に、決まった実行先が入る。
  指定したワーカーがその `agent` を持っていない(設定の `agents` に無い)と、ジョブは進まない。
- `kind` は `produce` だけ受け付ける(`review` と `fix` はワークフローが作る)。
- `expected_artifacts` は成果物ディレクトリからの相対パス(`/` 区切り、`..` 不可)。
- 応答: 新規なら 201、同じ `idempotency_key` が既にあれば既存のジョブを 200 で返す(本文の違いは見ない)。

### `GET /jobs?state=&root_id=&limit=`
`{"jobs": [Job...]}`。新しい順。`limit` の既定は 100、最大 1000。

### `GET /jobs/{id}`
Job。

### `GET /jobs/{id}/events`
`{"events": [{"id","job_id","at","type","from_state","to_state","attempt","actor","detail"}]}`

### `POST /jobs/claim`(worker)
```json
{"agents": ["claude", "codex"], "workdirs": ["/home/me/ajq/work", "/data/ajq/work"], "allowed_workdirs": ["/home/me/ajq/work"]}
```
200 で Job(`state=running`、`attempt`、`lease_until`)、ジョブが無ければ 204。

- `workdirs`(任意): ワーカーの `allowed_workdirs`。渡すと、`workdir` がこのどれかの中にあるジョブだけを渡す。外れたジョブは `queued` のまま残り、ほかのワーカーが claim できる。
  比較はパスの文字列だけで行う(サーバーからワーカーのディスクは見えない)。`C:\` や `\\server\share` で始まる Windows のパスは大文字小文字と `\`/`/` を区別せず、`/` で始まるパスは区別する。種類の違うパス同士は一致しない。シンボリックリンクの解決は、実行前にワーカーが行う。
- 省くと、今までどおり絞り込まない(古いワーカー向け)。
- `allowed_workdirs`(任意): ワーカーの設定ファイルの `allowed_workdirs` そのもの(`workdirs` はシンボリックリンクを解決した形も含む)。claim には影響せず、`GET /workers` で人に見せるためだけに使う。省いたワーカーは `workdirs` を報告したものとみなす。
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
`error_class` の一覧は [design.md](design.md#エラーの分類error_class)。

### `POST /jobs/{id}/approve`、`POST /jobs/{id}/cancel`
本文なし。Job を返す。

### `GET /workers`
```json
{"workers": [
  {"name": "ubuntu-worker", "display_name": "DW", "workdirs": ["/home/me/ajq/work"], "online": false, "agents": []},
  {"name": "win-worker", "display_name": "MV", "workdirs": ["C:\\ajq\\work", "D:\\data"], "online": true,
   "last_seen": "2026-12-21T12:40:05Z", "agents": ["claude", "codex"],
   "allowed_workdirs": ["C:\\ajq\\work"],
   "workdirs_mismatch": {"not_allowed": ["D:\\data"], "not_routed": []}}
]}
```
worker スコープを持つトークンの一覧(名前順)。`display_name` は tokens.json の `display_name`、無ければ `name`。
`last_seen` はそのワーカーが最後に claim(仕事の問い合わせ)かハートビートを送った時刻、`agents` は最後の claim で名乗った担当、`online` は `last_seen` が 2 分以内かどうか。
この3つはサーバーのメモリにだけあり、サーバーを再起動すると、各ワーカーが次に問い合わせるまで空になる。
`workdirs` は tokens.json の値(振り分けに使う。未設定なら `[]`)、`allowed_workdirs` はワーカーが最後の claim で報告した値(報告が無ければ項目ごと無い)。
`workdirs_mismatch` は両方があってずれているときだけ付く。`not_allowed` はワーカーが許可していない振り分け先(そこへ振り分けたジョブは実行されずに待ち続ける)、`not_routed` はサーバーが振り分けないワーカーのフォルダー(そこを指すジョブは登録が 400)。比較は `workdir` の振り分けと同じく、パスの文字列で行う。
ブラウザ画面は、担当を「Claude@MV」(担当@表示名)の形で出すのに使う。`jobs:read` が要る。

### `PUT /workers/{name}`(admin)
```json
{"display_name": "MV", "workdirs": ["C:\\ajq\\work", "D:\\data"]}
```
ワーカーのサーバー側の設定(tokens.json の `display_name` と `workdirs`)を変え、ファイルに書き戻す(一時ファイルに書いてから置き換える)。すぐに振り分けに効き、再起動は要らない。
- 省いた項目は変えない。`display_name` を空にするとトークン名で表示する。`workdirs` は前後の空白を除き、空行と重複を捨てる。絶対パスでなければ 400。
- 200 で `GET /workers` の1件と同じ形を返す。ワーカーでない名前は 404。
- 変えられるのはこの2つだけ。トークンのハッシュとスコープ、ワーカーの設定ファイルの `allowed_workdirs`(ワーカーの最後の確認)は変えられない。
- 変更はサーバーのログに、誰が何に変えたかを残す。

### `GET /agents`
`{"agents": [{"agent","paused_until","reason","consecutive_limits","updated_at"}]}`

### `GET /whoami`
`{"name": "reed", "scopes": ["jobs:approve", "jobs:cancel", "jobs:create", "jobs:read"]}`(スコープは名前順)。
ブラウザ画面が、出すボタンを決めるために使う。権限の判定は、各操作のときにサーバーが行う。

## Job の表現

`internal/store/types.go` の `Job` の JSON タグのとおり。時刻は RFC 3339(UTC)。
