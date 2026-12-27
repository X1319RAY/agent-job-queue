# セッション管理 設計書

状態: 実装版。2026-12-22 の設計案にユーザーの決定を反映。実機での確認は §13 を参照。
対象: ajq(`main`、4acd4a1 時点)

## 0. この文書について

複数のジョブにまたがって、AI がプロジェクトの目的・判断の経緯・作業の状況を引き継げるようにする。
ユーザーや Muse が CLI のセッションIDやコンテキストの状態を手で管理しなくて済むようにする。

方針:

- AI の常駐や汎用のオーケストレーションは新しく作らない。今のジョブキューと、CLI の再開機能(`mode=resume`)を使う。
- 足すのは「どのセッションを使うか」を決める台帳、セッション単位の直列化、切り替えの手順と記録だけにする。
- 依存パッケージは増やさない。マイグレーションは 1 本(`0005_sessions.sql`)にする。
- `session` を付けないジョブは、今とまったく同じに動く。

用語:

| 用語 | 意味 |
| --- | --- |
| **CLI セッション** | Claude Code / Codex が持つ会話履歴。`agent_session_id`(Claude の `session_id`、Codex の `thread_id`)で指す |
| **レーン**(lane) | 「プロジェクト × 担当(agent) × 役割(role)」ごとに、続けて使う 1 本の流れ。ajq が管理する。いつも高々 1 つの「現在の世代」を持つ |
| **世代**(generation) | レーンの中の 1 つの CLI セッション。切り替えると次の世代になる。世代は、実行マシン(ワーカー)と作業ディレクトリに固定される |
| **切り替え**(rotation) | レーンの現在の世代を終わらせ、引き継ぎ書を付けて新しい世代を始めること |
| **引き継ぎ書**(handoff) | 切り替えのときに、旧世代から新世代へ渡す構造化された文書(目的、決定事項、理由、成果物、未完了の作業、制約) |
| **憲章**(charter) | レーンの目的と制約を、依頼主が短く書いたもの。どの世代の引き継ぎ書にも必ず入る(任意) |

---

## 1. 現状の調査: 実現済みの部分と、足りない部分

### 1.1 すでにあるもの

| 機能 | 実装 | 根拠 |
| --- | --- | --- |
| 既存セッションの再開 | `POST /jobs` の `mode=resume` + `agent_session_id`。Claude は `--resume <id>`、Codex は `codex exec resume <id>`(カレントディレクトリ = `workdir`) | `internal/adapter/claude.go`、`codex.go`、design.md「コマンド」 |
| 新規セッションのIDの把握 | Claude の new はワーカーが UUID を先に決める(`--session-id`)。Codex の new は出力の `thread.started` から読む(C1 で確認済み)。heartbeat / complete / fail で `jobs.agent_session_id` に記録 | `internal/worker/worker.go` 199–268 行、`jobs.go` |
| セッションとワーカーの対応(推定) | resume で `target_worker` を省くと、そのセッションを前に実行したワーカーをサーバーが入れる(`sessionWorker`) | `internal/store/jobs.go` 124–131、298–305 行 |
| 同一セッションの直列化(部分的) | claim は「同じ `agent_session_id` の resume ジョブが `running` なら返さない」。ワーカーはセッションごとに `O_EXCL` のロックファイルを取り、取れなければ `session_busy`(試行を消費せず 30 秒後に再試行) | `jobs.go` `nextClaimable`、`worker/lock.go` |
| ワークフロー内の継続 | fix ジョブは、同じルートの最新の produce / fix のセッションを `mode=resume` で再開する。セッションが無ければ、元の依頼を添えて `mode=new` | `internal/store/workflow.go` `createFix`、`latestProducerSession` |
| 画面 | ジョブ詳細にセッションIDとコピーボタン。終わったジョブから「このセッションを続ける」で resume ジョブを作れる(担当と実行先は固定) | `internal/api/ui/app.js` 925、941、1052–1129 行 |
| 監査 | 状態の変化はすべて `job_events`(追記専用) | migrations/0001 |

### 1.2 足りないもの(要件との対応)

| 要件 | 足りないもの |
| --- | --- |
| 1. プロジェクト・担当・役割ごとのセッション管理 | 概念そのものが無い。依頼主がセッションIDを覚えて `mode=resume` を書く必要がある |
| 2. セッションIDと実行マシン・作業ディレクトリの紐づけ、自動選択 | マシンは過去のジョブから推定するだけ。作業ディレクトリは紐づいておらず、別の `workdir` で resume すると Claude はセッションを見つけられない(後述 U-S1)。どのセッションを使うかを選ぶ仕組みが無い |
| 3. 同一セッションへのジョブの直列化 | (a) 新規セッションを作るジョブは直列化の対象外。同じ目的の new ジョブが 2 つ同時に走ると、セッションが 2 本に分かれる。(b) Codex の new はIDが完了時まで分からないため、実行中は直列化に使えない。(c) 同じセッションの待ちジョブの順序は保証していない(バックオフ中のジョブを後のジョブが追い越す)。(d) ワークフローの途中(review の実行中)に、同じセッションへの別の依頼が割り込める |
| 4. 切り替えの申告と客観的な状態の把握 | 何も無い。再開の失敗は `nonzero_exit` などに紛れ、区別できない。トークン使用量は Codex の `usage` を `result.agent.usage` に入れるだけで、Claude は読んでいない |
| 5. 引き継ぎと記録 | 何も無い |
| 6. 失敗時の対応 | 一般の再試行・`dead` だけ。履歴の消失や、中断された試行の途中経過が履歴に残る問題は扱っていない |
| 7. 互換性 | (新機能の制約) |
| 8. 画面 | セッションの一覧、状態、切り替えの履歴が無い |

---

## 2. 全体の設計

```text
依頼主(Muse / ユーザー/ 画面)
   │ POST /jobs {..., "session": {"project": "video-x", "role": "editor"}}
   ▼
ajq server ── session_lanes(レーン) ── agent_sessions(世代) ── session_events(履歴)
   │  claim のときに、レーンの現在の世代から mode と agent_session_id を決める(遅延束縛)
   │  レーン単位で直列化する
   ▼
ajq worker ── 今までどおり new / resume を実行。結果に「切り替えの申告」と使用量を付けて返す
```

要点:

1. **依頼主はレーンの名前だけを書く。** セッションIDは書かない。
2. **セッションの選択は claim のときに行う**(登録のときではない)。登録から実行までの間に切り替えが起きても、新しい世代で実行される。再試行のときも、その時点の世代を使う(最初の試行で作られたセッションに再開で戻れる)。
3. **直列化はレーン単位**。新規セッションを作るジョブも、Codex のIDが分からない間も、同じレーンなら同時には走らない。
4. **切り替えはジョブとジョブの間だけ**で行う。実行中のジョブを止めて切り替えることはしない。
5. **切り替えは、旧世代自身に引き継ぎ書を書かせる**(read_only の resume ジョブ)。旧世代が使えないときは、ajq が DB の記録から機械的に作る(「劣化した引き継ぎ」として明示する)。
6. **判断は ajq のルール(と AI の申告)で自動に行い、人間は必要なときだけ入る。** 自動で決められない場合はレーンを `blocked` にして画面に出す。黙って新しいセッションに逃げない。

---

## 3. データモデル

マイグレーション `internal/store/migrations/0005_sessions.sql`。時刻は今までどおり UTC の Unix ミリ秒。

### 3.1 `session_lanes`(レーン)

| 列 | 型 | 説明 |
| --- | --- | --- |
| `id` | TEXT PK | UUIDv7(ジョブと同じ生成方法) |
| `project` | TEXT NOT NULL | プロジェクト名。`^[a-z0-9][a-z0-9._-]{0,63}$` |
| `agent` | TEXT NOT NULL | `claude` / `codex` |
| `role` | TEXT NOT NULL | 役割。同じ書式。省略時は `main` |
| `target_worker` | TEXT NOT NULL | 実行するワーカー(worker スコープのトークン名) |
| `workdir` | TEXT NOT NULL | 作業ディレクトリ(ワーカー上の絶対パス。登録時の文字列のまま) |
| `state` | TEXT NOT NULL | `active` / `rotating` / `blocked` / `closed`(§5.1) |
| `current_generation_id` | TEXT | `agent_sessions.id`。`active` / `rotating` のとき NOT NULL |
| `charter` | TEXT | 憲章(目的と制約。8,000 文字まで。任意) |
| `policy` | TEXT NOT NULL DEFAULT '{}' | 自動切り替えのしきい値など(§6.3)。JSON。未指定の項目はサーバーの既定値 |
| `rotation_request` | TEXT | 保留中の切り替え要求(JSON: `{trigger, reason, detail, requested_by, job_id, at}`)。無ければ NULL |
| `blocked_reason` | TEXT | `blocked` の理由コードと説明(JSON) |
| `consecutive_failures` | INTEGER NOT NULL DEFAULT 0 | レーンのジョブの連続失敗回数(成功で 0) |
| `created_by` | TEXT NOT NULL | 作ったトークン名 |
| `created_at`、`updated_at` | INTEGER NOT NULL | |

- `UNIQUE (project, agent, role)`。
- 1 つのレーンは 1 台のワーカーと 1 つの作業ディレクトリに固定する(CLI のセッションファイルがそのマシンの、そのディレクトリに紐づくため)。

### 3.2 `agent_sessions`(世代)

| 列 | 型 | 説明 |
| --- | --- | --- |
| `id` | TEXT PK | UUIDv7 |
| `lane_id` | TEXT NOT NULL REFERENCES session_lanes(id) | |
| `generation` | INTEGER NOT NULL | 1 から数える。`UNIQUE (lane_id, generation)` |
| `agent` | TEXT NOT NULL | レーンと同じ(UNIQUE 制約のため複製) |
| `agent_session_id` | TEXT | CLI のセッションID。最初のジョブが報告するまで NULL |
| `worker`、`workdir` | TEXT NOT NULL | 作った時点のレーンの値(後で比べるため複製) |
| `state` | TEXT NOT NULL | `pending`(IDがまだ無い)/ `active` / `retired`(切り替えで終了)/ `lost`(履歴が消えた・再開できない) |
| `predecessor_id` | TEXT REFERENCES agent_sessions(id) | 前の世代 |
| `switch_trigger` | TEXT | この世代を始めた契機: `initial` / `self_report` / `auto_threshold` / `history_lost` / `manual` / `adopt` |
| `switch_reason` | TEXT | 理由コード(§6.1)と説明(JSON) |
| `handoff_json` | TEXT | 引き継ぎ書(§7)。`initial` / `adopt` では NULL |
| `handoff_source` | TEXT | `agent`(旧世代が書いた)/ `digest`(ajq が記録から作った)/ NULL |
| `degraded` | INTEGER NOT NULL DEFAULT 0 | 引き継ぎが劣化しているか(旧世代が書けなかった) |
| `handoff_job_id` | TEXT REFERENCES jobs(id) | 引き継ぎ書を書いたジョブ |
| `job_count` | INTEGER NOT NULL DEFAULT 0 | この世代で成功したジョブの数 |
| `last_input_tokens` | INTEGER | 直近のジョブの入力トークン数(取れたときだけ。§6.3) |
| `resume_failures` | INTEGER NOT NULL DEFAULT 0 | 連続した `session_not_found` の回数 |
| `last_end` | TEXT | この世代で直近に実行した試行の終わり方: `completed` / `failed` / `interrupted`(タイムアウト、リース切れ、取り消し、ワーカー停止)。次の試行に「中断された」前文を付けるかの判定に使う(§6.1、§8.3) |
| `created_at`、`activated_at`、`ended_at`、`last_used_at` | INTEGER | |

- `UNIQUE (agent, agent_session_id)`(NULL を除く部分インデックス)。1 つの CLI セッションは、どれか 1 つのレーンの 1 つの世代にだけ属する(重複登録の防止)。

### 3.3 `session_events`(履歴)

`job_events` と同じ形の追記専用の表。UPDATE / DELETE はトリガーで拒否する。

| 列 | 説明 |
| --- | --- |
| `id` INTEGER PK、`lane_id`、`generation_id`、`job_id`(任意)、`at`、`type`、`actor`、`detail`(JSON) | |

主な `type`: `lane_created`、`generation_started`、`session_bound`(ジョブに世代を割り当てた)、`session_id_recorded`、`rotation_requested`、`rotation_suppressed`(しきい値や回数制限で見送った)、`handoff_started`、`handoff_completed`、`handoff_failed`、`generation_retired`、`generation_lost`、`lane_blocked`、`lane_unblocked`、`lane_closed`、`charter_updated`、`session_adopted`。

### 3.4 `jobs` に足す列

| 列 | 説明 |
| --- | --- |
| `lane_id` TEXT REFERENCES session_lanes(id) | レーンのジョブなら入る。ワークフローの子ジョブのうち fix はルートの値を引き継ぐ(review は入れない。§9.3) |
| `generation_id` TEXT REFERENCES agent_sessions(id) | 直近の claim で割り当てた世代 |
| `lane_op` TEXT CHECK (lane_op IN ('handoff')) | 切り替えのために ajq が作るジョブの印。通常のジョブは NULL |
| `session_preamble` TEXT | claim のときに決めた、プロンプトの前に付ける文(引き継ぎ書など)。監査のために保存する |

`jobs.kind` の CHECK 制約は変えない(SQLite で表を作り直す必要があるため)。引き継ぎのジョブは `kind=produce`、`lane_op=handoff`、`auto_review=0` で表す。

インデックス: `jobs(lane_id, state, created_at) WHERE lane_id IS NOT NULL`。

---

## 4. API

既存のエンドポイントと形は変えず、項目とエンドポイントを足す。

### 4.1 `POST /jobs` に足す項目

```json
{
  "idempotency_key": "2026-12-22-scene-04-edit",
  "agent": "claude",
  "permission": "workspace_write",
  "workdir": "C:\\work\\video-x",
  "target_worker": "win-worker",
  "session": {
    "project": "video-x",
    "role": "editor",
    "charter": "任意。レーンを新しく作るときだけ使う"
  },
  "prompt": "..."
}
```

- `session` を付けたジョブを「レーンのジョブ」と呼ぶ。`session` が無ければ今までどおり(`mode=new` / `mode=resume`)。
- `session` と `mode=resume` / `agent_session_id` は同時に指定できない(400 `validation`)。`mode` は省くか `"new"` にする(保存上は `new` で、claim のときに決め直す)。
- レーン `(project, agent, role)` が無ければ、このジョブの `target_worker` と `workdir` で作る(自動作成。§12 R1)。
  `target_worker` の補完は今の規則どおり(ワーカーが 1 台なら省略可)。
- レーンがあれば:
  - `target_worker` を省いたら、レーンの値を入れる。指定してレーンと違えば 400(`lane_mismatch`。メッセージにレーンの値を出す)。
  - `workdir` を省いたら、レーンの値を入れる。指定してレーンと違えば 400(`lane_mismatch`)。比較は `workpath` の既存の規則(Windows のパスは大文字小文字と区切りを区別しない)。
  - レーンが `closed` なら 409(`lane_closed`)。`blocked` / `rotating` なら受け付けて `queued` にする(実行は待つ)。
  - `charter` は無視する(変えるのは `PUT /sessions/{id}`)。
- 応答の Job に `lane_id` が入る。冪等キーは登録者ごとに照合し、入力の異なる再送は 409 にする。
- 必要なスコープは今と同じ(`jobs:create` / `jobs:propose`)。レーンの自動作成にも追加のスコープは要らない(`jobs:propose` のジョブは承認待ちのまま)。ただし `/sessions` での変更は `jobs:create` と所有者確認が要る(§4.3)。

### 4.2 Job の表現に足す項目

`lane_id`、`generation_id`、`lane_op`、`session_preamble`(あるときだけ)。
`GET /jobs` に `lane_id=` の絞り込みを足す。

### 4.3 セッション(レーン)のエンドポイント

| メソッドとパス | スコープ | 内容 |
| --- | --- | --- |
| `GET /sessions?project=&state=` | `jobs:read` | レーンの一覧。各レーンに現在の世代の要約(世代番号、状態、IDの有無、`job_count`、`last_used_at`、`degraded`)、待ちと実行中のジョブ数、ワーカーのオンライン状態を付ける |
| `GET /sessions/{lane_id}` | `jobs:read` | レーン、全世代(新しい順。引き継ぎ書を含む)、保留中の切り替え要求 |
| `GET /sessions/{lane_id}/events` | `jobs:read` | `session_events` |
| `POST /sessions` | `jobs:create`(既存レーンは作成者か持ち主だけ) | レーンを明示的に作る。`{project, agent, role, target_worker, workdir, charter, policy, adopt_session_id}`。同じキーがあり内容が同じなら 200 で既存を返し、違えば 409(`lane_conflict`)。`adopt_session_id`(任意)は既存の CLI セッションを第 1 世代として取り込む(§10) |
| `PUT /sessions/{lane_id}` | `jobs:create`(既存レーンは作成者か持ち主だけ) | `charter` と `policy` だけを変える(`target_worker` / `workdir` は変えられない。変えたいときは切り替えで行う) |
| `POST /sessions/{lane_id}/rotate` | `jobs:create`(既存レーンは作成者か持ち主だけ) | 手動の切り替え。空白以外の説明(detail)が必須。`{"reason": "manual", "detail": "...", "handoff": "agent" \| "digest", "target_worker": 任意, "workdir": 任意}`。`target_worker` / `workdir` を変えると、新世代から実行先が変わる(旧マシンが壊れたときの移設) |
| `POST /sessions/{lane_id}/unblock` | `jobs:create`(既存レーンは作成者か持ち主だけ) | `blocked` を解く。`{"action": "retry" \| "rotate", "detail": "..."}`。`retry` は同じ世代でもう一度試す、`rotate` は切り替える(`handoff` は必ず `digest` になる) |
| `POST /sessions/{lane_id}/close` | `jobs:create`(既存レーンは作成者か持ち主だけ) | レーンを閉じる。待ちのジョブがあれば 409(先に取り消す)。閉じたレーンの名前は再利用できない |

セッションの変更はジョブ登録権限で行う。手動切り替えと解除は理由を必須とし、認証された実行者とともに session_events に残す。
読み取り権限がない場合、変更の応答は id と state のみ。従来のジョブ承認条件は変えない。

エラーコードを足す: 400 `lane_mismatch`、409 `lane_conflict`、409 `lane_closed`、409 `invalid_state`(今のレーンの状態ではできない操作)。

### 4.4 ワーカー API の変更

- `POST /jobs/claim` の本文に `"features": ["session_lanes"]` を足す。**このフィーチャーを名乗らないワーカーには、レーンのジョブを渡さない**(古いワーカーはプロンプトの前文を付けられないため)。
- claim の応答(Job)には、決め直した `mode` / `agent_session_id` と `session_preamble` が入る。
- `complete` / `fail` の `result` に任意の項目を足す:
  - `session_signal`: `{"rotate": true, "reason": "context_bloat", "detail": "..."}`(ワーカーが最終メッセージから読み取ったもの。§6.2)
  - `usage`: `{"input_tokens": n, "cached_input_tokens": n, "output_tokens": n}`(取れたときだけ)
- `error_class` に `session_not_found` を足す(§8.1)。
- 古いサーバーは知らない項目を 400 で拒むので、今までどおり**サーバーを先に更新する**。

### 4.5 CLI

```text
ajq session list [--project P]
ajq session get <lane_id | project/agent/role>
ajq session events <lane>
ajq session rotate <lane> --reason TEXT [--digest]
ajq session unblock <lane> --action retry|rotate --reason TEXT
ajq session close <lane>
ajq job submit -f job.json [--project P [--role R]]   # session の指定項目を上書きする。role の既定は main
```

---

## 5. 状態遷移

### 5.1 レーン(`session_lanes.state`)

```text
         (作成: 第1世代 pending)
                 │
                 ▼
   ┌────────► active ──── 切り替え要求 + レーンのジョブが動いていない ───► rotating
   │            │  ▲                                                       │
   │            │  └──────── 引き継ぎ完了(新世代 pending を current に)────┤
   │            │                                                          │
   │            └── 自動で決められない失敗 ──► blocked ◄── 引き継ぎで判断不能 ┘
   │                                             │
   └──────────── unblock(retry / rotate)─────────┘

active / blocked ── close ──► closed(終端。待ちジョブが無いこと)
```

| 遷移 | 契機 | 条件 |
| --- | --- | --- |
| → `active` | レーン作成 | 第 1 世代(`pending`、`switch_trigger=initial`)を作る |
| `active` → `rotating` | 切り替え要求が保留されていて、レーンに `running` のジョブが無い | complete / fail / 手動の rotate / claim の中で判定する。引き継ぎジョブを作る(§7.2) |
| `rotating` → `active` | 引き継ぎジョブの完了、または digest で作成 | 旧世代を `retired`(または `lost`)、新世代(`pending`)を current にする |
| `active` → `blocked` | §8 の「人間の判断が要る」失敗 | `blocked_reason` を書く |
| `rotating` → `blocked` | 引き継ぎで判断できない場合(§8.6) | |
| `blocked` → `active` / `rotating` | `POST /sessions/{id}/unblock` | `retry` なら `active`、`rotate` なら `rotating` |
| `active` / `blocked` → `closed` | `POST /sessions/{id}/close` | |

`rotating` と `blocked` の間は、引き継ぎジョブ以外のレーンのジョブを claim で返さない(`queued` のまま待つ)。

### 5.2 世代(`agent_sessions.state`)

```text
pending ── 最初のジョブが CLI セッションIDを報告 ──► active ── 切り替え ──► retired
   │                                                  │
   │                                                  └── 履歴消失の確定(§8.1)──► lost
   └── 一度も実行されずに切り替え ──► retired
```

- IDの記録: Claude はワーカーが最初の heartbeat で送る(今と同じ)。Codex は complete / fail で送る。失敗した試行でも、IDが報告されれば記録する(セッションは作られているため)。
- 同じ世代に違うIDが報告された場合(U6: Claude の `--resume` で `session_id` が変わるか未確認)は、新しい値で上書きし、`session_id_recorded` イベントに前後の値を残す(今の「最新の値を再開する」方針と同じ)。

### 5.3 ジョブの状態

ジョブの状態遷移(`jobs.state`)は変えない。claim の条件が増えるだけ(§6.4)。

---

## 6. 選択・切り替えの判断・排他制御

### 6.1 claim のときの世代の割り当て(遅延束縛)

レーンのジョブを claim するとき、同じトランザクションの中で:

1. レーンの `current_generation_id` を読み、`generation_id` に入れる。
2. 世代に `agent_session_id` があれば `mode=resume`、`agent_session_id=<それ>`。
   無ければ `mode=new`(Claude はワーカーが UUID を決める。Codex は出力から読む)。
3. `mode=new` で、世代に引き継ぎ書(または憲章)があれば、`session_preamble` を組み立てて保存する(§7.3)。
   `mode=resume` で、世代の `last_end` が `interrupted`(`lease_expired` / `timeout` / `worker_shutdown` / 取り消し)なら、
   「前の試行は途中で中断された。履歴に残る途中の作業を確認してから続けること」という前文を入れる(§8.3)。
4. 世代の `worker` / `workdir` とジョブの `target_worker` / `workdir` が一致することを確かめる(移設の直後などの不整合を防ぐ)。一致しなければ claim せず、レーンを `blocked`(`binding_mismatch`)にする。
5. `session_bound` イベントを記録する。

ワーカーの処理は今と同じ(`mode` と `agent_session_id` を見て new / resume を組み立てる)。違いは前文を付けることと、結果に `session_signal` / `usage` を足すことだけ。

### 6.2 AI の申告(要件 4)

レーンのジョブ(引き継ぎジョブを除く)で、`output_schema` が無いとき、ワーカーはプロンプトの末尾に次の指示を付ける:

```text
[ajq session]
This job continues a long-running session. If you judge that this session should be replaced by a fresh one
— your understanding of earlier context is confused, the task's premises have changed substantially,
or the conversation has grown too large to work reliably — finish your normal answer, then add one final line:
AJQ-SESSION-ROTATE: {"reason": "confusion|premise_change|context_bloat|other", "detail": "<one sentence>"}
Do not add this line otherwise. It does not stop or change this job.
```

- ワーカーは最終メッセージの**最後の行**だけを見る。書式が合えば `result.session_signal` に入れ、`result.text` からその行を取り除く。合わなければ何もしない(誤検知で切り替えない)。
- 申告はジョブの成否に影響しない。
- `output_schema` があるジョブでは申告を求めない(Codex の `--output-schema` では最終メッセージがスキーマに縛られ、Claude ではスキーマの検証に影響するため)。この場合は §6.3 の客観的な判断だけになる。
- 申告の内容(プロンプト由来の可能性がある)で権限は変えない。切り替えても `permission`、`mode` の決め方、実行先は変わらない。

### 6.3 ajq 側の客観的な判断

サーバーは complete / fail の処理の中で、レーンのジョブについて次を更新・判定する。

| 信号 | 取り方 | 既定の扱い |
| --- | --- | --- |
| 再開の失敗(`session_not_found`) | ワーカーが分類(§8.1) | §8.1 の手順。条件を満たせば `history_lost` で自動切り替え |
| AI の申告 | `result.session_signal` | 切り替えを要求する(`self_report`) |
| 入力トークン数 | Claude: 結果 JSON の `usage`(UNVERIFIED U-S3)、Codex: `turn.completed` の `usage`(C1) | `policy.max_input_tokens` を超えたら切り替えを要求(`auto_threshold`)。**既定は無効**(値の意味が未確認のため) |
| 世代のジョブ数 | `agent_sessions.job_count` | `policy.max_jobs_per_generation` を超えたら要求。**既定は無効** |
| 連続失敗 | `session_lanes.consecutive_failures` | 切り替えの契機には**しない**(依頼の中身の問題かもしれないため)。`policy.warn_after_failures`(既定 3)で画面に警告を出すだけ |

`policy` の既定値:

```json
{
  "self_report": true,
  "max_input_tokens": null,
  "max_jobs_per_generation": null,
  "min_jobs_before_self_rotate": 1,
  "max_rotations_per_day": 3,
  "on_history_lost": "rotate",
  "warn_after_failures": 3
}
```

ループの防止:

- `min_jobs_before_self_rotate`: 世代で成功したジョブがこの数に満たないうちの申告は見送る(`rotation_suppressed`)。新世代の最初のジョブで AI がすぐまた切り替えを言い出すのを防ぐ。
- `max_rotations_per_day`: 直近 24 時間の自動の切り替え(`self_report` / `auto_threshold` / `history_lost`)がこの数に達したら、次の要求でレーンを `blocked`(`rotation_limit`)にする。手動は数えない。

### 6.4 排他制御(要件 3)

**サーバー(claim の条件に足すもの)** — `nextClaimable` の WHERE に追加する:

1. **レーンで 1 本だけ**: 同じ `lane_id` のジョブが `running` なら返さない。
2. **レーンの状態**: レーンが `blocked` / `closed` なら返さない。`rotating` なら `lane_op='handoff'` のジョブだけを返す。
3. **レーンの中は先着順**: 同じレーンに、自分より古い(`created_at`, `id`)`queued` のジョブがあれば返さない(バックオフ中の古いジョブを追い越さない)。引き継ぎジョブは例外として最優先。
4. **ワークフローの途中は割り込ませない**: 同じレーンに、`review_status` が `pending` / `changes_requested` の別のルートがあれば、そのルートの子ジョブ以外は返さない(review の実行中に別の依頼が割り込み、fix が他人の変更の上で走るのを防ぐ。§12 R4)。
5. **今の条件は残す**: 同じ `agent_session_id` の resume が `running` なら返さない(レーン外の明示の resume との衝突を防ぐ)。
6. ワーカーが `features` に `session_lanes` を名乗っていなければ、レーンのジョブを返さない。

これらはすべて今の claim のトランザクション(`BEGIN IMMEDIATE`)の中で評価するので、API の同時リクエストや `ajq reap` と競合しない。

**ワーカー** — 今のセッションごとの `O_EXCL` ロックをそのまま使う。サーバーの条件をすり抜けた場合(リースの期限切れ後も、通信が切れた旧プロセスが CLI を動かしている、など)の最後の防御になる。レーンは 1 台のワーカーに固定なので、ロックファイルが効く範囲(1 台)と一致する。

**明示の resume との関係**: `mode=resume` で、あるレーンの世代に属する `agent_session_id` を指定したジョブは、登録時にそのレーンの `lane_id` を自動で付ける(レーンの直列化と先着順に入る)。ただし世代の割り当て(§6.1)は行わず、指定されたIDのまま実行する。旧世代(`retired` / `lost`)のIDを指定した場合は、レーンを付けずに今までどおり実行する(調査や復旧のため)。

---

## 7. 切り替えと引き継ぎ(要件 5)

### 7.1 流れ

```text
切り替え要求(申告 / しきい値 / 履歴消失 / 手動)
  │  rotation_request に保存、rotation_requested イベント
  ▼
レーンに running のジョブが無くなったら rotating
  │
  ├─ 旧世代が再開できる(active で ID あり、handoff=agent)
  │     → 引き継ぎジョブ(旧世代を read_only で resume、出力スキーマ付き)
  │         ├─ succeeded → 引き継ぎ書 = AI の出力 + ajq の記録(handoff_source=agent)
  │         └─ dead      → 引き継ぎ書 = ajq の記録だけ(handoff_source=digest, degraded=1)
  │                         ※ dead の原因が session_not_found なら旧世代は lost
  │
  └─ 旧世代が再開できない(lost / pending / handoff=digest)
        → 引き継ぎ書 = ajq の記録だけ(digest。lost なら degraded=1)
  ▼
新世代(pending)を作り current に。旧世代は retired(または lost)。active に戻す
  ▼
次のレーンのジョブが new で実行され、前文として引き継ぎ書を受け取る
```

- 切り替えだけのために人間の判断は要らない(要件 5)。人間が要るのは §8 で `blocked` になった場合だけ。
- 切り替えの間に届いたジョブは `queued` で待ち、新世代で実行される(遅延束縛)。
- 手動の `digest` 指定は、旧世代が使えるが、その AI に要約させたくない場合(混乱がひどいなど)のため。この場合は `degraded=0`(意図した選択なので)。

### 7.2 引き継ぎジョブ

| 項目 | 値 |
| --- | --- |
| `kind` / `lane_op` | `produce` / `handoff` |
| `agent`、`target_worker`、`workdir` | 旧世代の値 |
| `mode` / `agent_session_id` | `resume` / 旧世代のID(§6.1 の割り当てはしない) |
| `permission` | `read_only`(固定) |
| `output_schema` | `HandoffOutputSchema`(下記) |
| `auto_review` | false |
| `max_attempts` | 2 |
| `idempotency_key` | `<lane_id>:handoff:<旧世代の generation>` |
| `created_by` | `system` |
| `title` | `session handoff: <project>/<agent>/<role> gen <n>` |
| `tier` / `model` | 直近のレーンのジョブと同じ |

プロンプト(要旨):

```text
This session is being replaced by a fresh one (reason: <reason>).
Write a handoff for your successor, who will not see this conversation.
Include only what is still true now. Prefer concrete paths, names, and decisions over narrative.
```

`HandoffOutputSchema`(strict 形式):

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["purpose", "decisions", "artifacts", "open_tasks", "constraints", "notes"],
  "properties": {
    "purpose":     {"type": "string"},
    "decisions":   {"type": "array", "items": {"type": "object", "additionalProperties": false,
                    "required": ["decision", "reason"],
                    "properties": {"decision": {"type": "string"}, "reason": {"type": "string"}}}},
    "artifacts":   {"type": "array", "items": {"type": "object", "additionalProperties": false,
                    "required": ["path", "description"],
                    "properties": {"path": {"type": "string"}, "description": {"type": "string"}}}},
    "open_tasks":  {"type": "array", "items": {"type": "string"}},
    "constraints": {"type": "array", "items": {"type": "string"}},
    "notes":       {"type": "string"}
  }
}
```

引き継ぎジョブはレーンの `job_count` に数えない。引き継ぎ書の大きさは 32,000 文字までとし、超えたら `notes` から切り詰めて `truncated: true` を付ける(U11: Claude のプロンプトは引数で渡すため)。

### 7.3 引き継ぎ書の形と、新世代への渡し方

`agent_sessions.handoff_json`:

```json
{
  "lane": {"project": "video-x", "agent": "claude", "role": "editor"},
  "from_generation": 2, "to_generation": 3,
  "trigger": "self_report", "reason": "context_bloat", "detail": "...",
  "source": "agent", "degraded": false,
  "charter": "(レーンの憲章)",
  "agent_handoff": { "purpose": "...", "decisions": [], "artifacts": [], "open_tasks": [], "constraints": [], "notes": "" },
  "digest": {
    "recent_jobs": [
      {"job_id": "...", "title": "...", "state": "succeeded", "review_status": "approved",
       "finished_at": "...", "artifact_dir": "...", "artifacts": ["report.md"], "result_tail": "(最終メッセージの末尾 500 文字)"}
    ],
    "unfinished_jobs": [{"job_id": "...", "title": "...", "state": "queued"}]
  }
}
```

- `digest` はいつも ajq が DB から作る(AI に頼らない)。旧世代の直近 10 件のジョブ、成果物の一覧、待ち・実行中のジョブ。
- `agent_handoff` は `source=agent` のときだけ。
- 前文(`session_preamble`)は、これを Markdown にしたもの:

```text
## ajq session handoff (video-x / claude / editor, generation 3)
You are continuing work started in an earlier session that you cannot see.
Reason for the new session: context_bloat
[degraded のとき] The previous session could not be resumed (history lost). This handoff was rebuilt from ajq's records only; verify the current state of files before relying on it.
### Charter / Purpose / Decisions (and why) / Artifacts / Open tasks / Constraints / Recent jobs
---
## This job
```

- 前文は、その世代を `mode=new` で始めるジョブにだけ付ける。最初のジョブが失敗しても、セッションIDが報告されていれば次の試行は resume になり、前文は付かない(すでに履歴にあるため)。IDが報告されずに終わった場合は、次の試行でもう一度付く。
- 憲章はジョブの承認対象外で、実行時(claim)に最新の内容を新規セッションの前文に適用する。承認済みの待機ジョブにも変更が反映される。切り替え理由の自由記述は記録に残し、引き継ぎジョブと新世代のプロンプトには理由コードだけを渡す。手動操作のコードは manual に固定する。
- レーンを作ったときの第 1 世代でも、憲章があれば前文として渡す。

---

## 8. 失敗時の挙動(要件 6)

原則: **失敗の種類を区別して記録し、自動で正しく直せると確かめられる場合だけ自動で切り替える。それ以外は今の再試行に任せるか、`blocked` にして人間に見せる。**

### 8.1 セッションの再開に失敗した(履歴の消失を含む)

ワーカーは resume のジョブで次を満たすとき、`error_class=session_not_found`(試行を消費する)に分類する:

- 終了コードが 0 以外、かつ
- 標準エラーか結果の文言が、設定の `session_not_found_patterns` に合う。
  既定(UNVERIFIED U-S2): Claude `(?i)no conversation found`、Codex `(?i)(no (rollout|session|thread) found|session .* not found)`。

サーバーの扱い(complete / fail のトランザクションの中):

1. ジョブの `target_worker` / `workdir` が世代の `worker` / `workdir` と一致しない → **設定の問題**。レーンを `blocked`(`binding_mismatch`)。切り替えない。
2. 一致する → 世代の `resume_failures` を 1 増やす。ジョブは今の規則で再試行(バックオフ)。
3. `resume_failures` が 2 に達した(別の試行で 2 回続けて見つからない)→ 履歴の消失と判断し、世代を `lost`、`generation_lost` を記録する。
   - `policy.on_history_lost = "rotate"`(既定): `history_lost` で切り替えを要求する(digest、`degraded=1`)。失敗したジョブ自身は、まだ試行が残っていれば新世代で再試行される(遅延束縛)。
   - `"block"`: レーンを `blocked`(`history_lost`)。
4. resume が成功したら `resume_failures` を 0 に戻す。試行を消費しない `session_busy` と `rate_limited` は中断状態、再開失敗回数、レーンの連続失敗回数を変えない。

`session_not_found` に分類されない再開の失敗(認証切れ、CLI の異常終了など)は、今の `nonzero_exit` などのまま扱い、切り替えない。

### 8.2 通信断

- ワーカーからサーバーに届かない間、結果は今の outbox に残り、つながってから送られる。
- リースが切れるとジョブは `queued` に戻る(今の挙動)。レーンには `running` のジョブが無くなるので、次の claim の対象になりうるが:
  - レーンは同じワーカーに固定されている。そのワーカーで旧プロセスが CLI を動かし続けていれば、セッションのロックファイルで `session_busy` になり、同時に同じ履歴へ書き込むことは無い。
  - 通信が戻ると旧プロセスの heartbeat は 409 になり、プロセスツリーを止めて結果を捨てる(今の挙動)。
- 捨てた試行の途中経過は CLI の履歴に残る。次の試行は §6.1 の前文(「前の試行は中断された」)を付けて再開する。
- 通信断は切り替えの契機にしない。

### 8.3 中断された試行(タイムアウト、取り消し、ワーカーの停止)

- 履歴が途中で終わっている可能性がある。CLI の履歴ファイルが壊れていれば、次の resume が `session_not_found` か別のエラーで失敗し、§8.1 か通常の再試行で扱われる。
- 取り消したジョブ(`cancelled`)の後のレーンのジョブにも、「直前のジョブが中断された」前文を付ける(`agent_sessions.last_end` で判定する。同じジョブの再試行か別のジョブかは問わない)。

### 8.4 重複登録

| 場面 | 対応 |
| --- | --- |
| 同じジョブの二重登録 | 今の `idempotency_key`。変更なし |
| 同じレーンの二重作成(自動作成の競合) | `UNIQUE (project, agent, role)`。同じトランザクションで「無ければ作る」を行い、競合したら既存を使う |
| 同じ `(project, agent, role)` で別のワーカー / 作業ディレクトリ | 400 `lane_mismatch`(自動作成時)/ 409 `lane_conflict`(`POST /sessions`)。黙って別のレーンを作らない |
| 1 つの CLI セッションを 2 つのレーン(世代)に登録 | `UNIQUE (agent, agent_session_id)`。`adopt` で既に属しているIDを指定すると 409 |
| レーン外の明示の resume が、レーンのセッションを指す | §6.4 のとおりレーンに入れて直列化する |
| 空のレーンに 2 つのジョブ | レーンの直列化により 1 つ目だけが new で走る。2 つ目は 1 つ目の後に、記録されたIDで resume になる |

### 8.5 ワーカーの停止

- レーンのジョブは固定先のワーカーでしか動かない。ワーカーが止まっている間は `queued` のまま待つ(今の `target_worker` と同じ)。
- 実行中に止まった場合は、リースの期限切れで再試行(試行を消費)。上限に達すれば `dead`。
- **別のワーカーに自動で移さない**(セッションファイルがそのマシンにしか無いため)。
- 画面のレーン一覧に「ワーカーがオフライン」(`GET /workers` の `online`)を出す。
- 長く戻らない場合、人間が `POST /sessions/{id}/rotate` に `target_worker` / `workdir` を付けて移設できる。旧ワーカーに届かないので引き継ぎは `digest`、`degraded=1`。

### 8.6 引き継ぎジョブの失敗

| 原因 | 対応 |
| --- | --- |
| `session_not_found` | 旧世代を `lost`。digest で切り替えを続ける(`degraded=1`) |
| `rate_limited` / `session_busy` | 今の規則で待つ(試行を消費しない)。レーンは `rotating` のまま |
| そのほかで `dead`(出力がスキーマに合わない、タイムアウトなど) | digest で切り替えを続ける(`degraded=1`)。`handoff_failed` に原因を記録 |
| 取り消された | 切り替えを中止してレーンを `blocked`(`handoff_cancelled`)。人間が取り消したので、人間が次を決める |

### 8.7 しきい値を超えた切り替えの繰り返し

§6.3 の `max_rotations_per_day` で `blocked`(`rotation_limit`)。

### 8.8 `blocked` の理由コード

`binding_mismatch`、`history_lost`(`on_history_lost=block` のとき)、`rotation_limit`、`handoff_cancelled`、`handoff_conflict`(引き継ぎジョブの冪等キーの競合)。
`blocked` になったら、待っているレーンのジョブは `queued` のまま止まる(`dead` にはしない)。
依頼主(Muse)は `GET /sessions` か、待ちが長いジョブの `lane_id` から気づける。

---

## 9. 互換性(要件 7)

### 9.1 今の使い方

- `session` を付けないジョブは、今の `mode=new` / `mode=resume` のまま動く(claim の追加の条件のうち、影響するのは §6.4 の 5 だけで、これは今と同じ)。
- **新規セッションで実行する選択肢**: `session` を付けなければよい。レーンを使いつつ今回だけ新しくしたい場合は、手動の切り替えを使う。
- 画面の「このセッションを続ける」は残す。元のジョブがレーンのジョブなら、同じレーンのジョブとして登録する(`session` を引き継ぐ)。

### 9.2 権限

- 権限は今までどおりジョブの `permission` と `mode` だけで決める。レーンや引き継ぎ書、AI の申告で権限は変わらない。引き継ぎジョブは常に `read_only`。
- 危険なフラグの禁止は変えない。
- 専用スコープは追加しない。既存のトークンファイルをそのまま使う。

### 9.3 レビュー・修正ループ

- produce がレーンのジョブなら、fix はルートの `lane_id` を引き継ぐ。fix のセッションは `latestProducerSession` ではなく、claim のときのレーンの現在の世代で決める(produce と fix の間に切り替えがあっても正しく続く)。`createFix` は、ルートにレーンがあれば `mode=new`、セッション無し、`lane_id` 付きで作る(claim で new に決まれば、ID 未報告の場合も含め、前文にルートの依頼全文を添える)。
- review はレーンに入れない(今までどおり、別の担当の新規セッション)。独立した目で見るため(§12 R5)。
- レーンの中のワークフローは §6.4 の 4 で割り込みを防ぐ。

### 9.4 ローリング更新

1. サーバーを更新する(マイグレーション 0005 が自動で適用される)。古いワーカーは `features` を送らないので、レーンのジョブを受け取らない。今のジョブは今までどおり動く。
2. ワーカーを更新する。
3. 依頼主(Muse)の手順書を更新して、`session` を使い始める。

---

## 10. 移行

- マイグレーション 0005 は表と列を足すだけ。既存のジョブは `lane_id` が NULL のまま。データの書き換えはしない。
- 今続けている作業を取り込む場合: `POST /sessions` に `adopt_session_id` を付ける(または画面のジョブ詳細から「このセッションをレーンにする」)。サーバーは、そのIDを最後に実行したジョブから `agent`、`target_worker`、`workdir` を読み、第 1 世代(`active`、`switch_trigger=adopt`)として登録する。ジョブが見つからない、または指定と食い違えば 400。
- 文書の更新(実装と同じ作業の中で):`docs/design.md`(データモデル、claim の条件、エラーの分類)、`docs/state-machine.md`(レーンと世代)、`docs/api.md`、`docs/muse-integration.md`(`session` の使い方と、`blocked` の扱い)、`docs/open-questions.md`(U-S1〜U-S5)、`docs/operations.md`(`jobs:create` または `jobs:propose` の扱い)、`setup/` の質問票(既存の登録権限)。ADR を 1 本足す(`0010-session-lanes.md`: 遅延束縛、レーン単位の直列化、引き継ぎを旧世代に書かせる判断)。

---

## 11. Web UI(要件 8)

- **「セッション」タブ**(一覧): プロジェクトごとにまとめ、レーンごとに 1 行。役割、担当@実行環境(`Claude@PC`)、作業ディレクトリ、状態のバッジ(`active` / `rotating` / `blocked` / `closed`)、世代番号、現在のセッションID(短縮とコピー)、世代のジョブ数、最終利用、警告(`degraded`、ワーカーがオフライン、連続失敗、保留中の切り替え要求)、待ち・実行中のジョブ数。
- **レーンの詳細**:
  - 現在の世代: ID、作られた契機と理由、ジョブ数、入力トークン(取れていれば)。
  - 関連ジョブ: このレーンのジョブ(新しい順。世代ごとに区切る)。ジョブ詳細へのリンク。
  - 切り替えの履歴: 世代ごとの時系列(契機、理由、劣化の有無、引き継ぎジョブへのリンク、引き継ぎ書を開閉して表示)。
  - `blocked` の理由と、取れる操作の説明。
  - 憲章の表示と編集(`jobs:create` または `jobs:propose`)。
  - ボタン(`jobs:create` または `jobs:propose` を持つときだけ表示): 「新しいセッションに切り替え」(理由の入力、引き継ぎを AI に書かせるか記録だけにするかの選択、必要なら実行先の変更)、「ブロックを解除」(もう一度試す / 切り替える)、「閉じる」。
- **ジョブ詳細**: レーン(リンク)と世代番号、`session_preamble`(開閉)、`session_signal`(あれば)を表示。
- **新規ジョブの画面**: 「セッション」欄(プロジェクトと役割。既存のレーンから選ぶか、新しく入力)。空欄なら今までどおりの新規セッション。レーンを選ぶと、実行環境と作業ディレクトリをレーンの値で埋めて固定する。
- 文言は `i18n.js` に日本語と英語の両方を足す。

---

## 12. ユーザー確認事項(決定済み)

| # | 事項 | 決定 | 他の案 |
| --- | --- | --- | --- |
| R1 | レーンの自動作成 | ジョブの登録で無ければ作る(`jobs:create` / `jobs:propose` で可)。Muse が名前を決めるだけで使い始められる | `POST /sessions` で明示的に作ったレーンだけを使える(打ち間違いで別レーンができない) |
| R2 | 履歴が消えたときの自動切り替え | 2 回続けて `session_not_found` で、実行先が一致していれば、記録だけの引き継ぎ(劣化と明示)で自動に切り替える | `blocked` にしてユーザーが決める(`policy.on_history_lost=block`) |
| R3 | 手動切り替え、憲章の編集、ブロック解除 | ジョブ登録権限で操作可能。切り替えと解除の理由・実行者を記録する | 専用スコープ案は不採用 |
| R4 | レーンの中でワークフローの途中に別の依頼を割り込ませないこと | 割り込ませない(review の間も同じレーンの別の依頼は待つ) | 割り込みを許す(待ちは短いが、fix が別の依頼の変更の上で走る) |
| R5 | review をレーンに入れるか | 入れない(毎回新規。独立性を保つ) | レビュー役のレーン(例: `role=reviewer`)を持たせ、前回の指摘を覚えさせる |
| R6 | 自動切り替えの上限 | 24 時間に 3 回。超えたら `blocked` | 回数や期間を変える |
| R7 | コンテキスト量とジョブ数のしきい値 | 既定は無効。U-S3 を実機で確かめてから値を決める | 最初から値を入れる(例: Claude で入力 150k トークン) |
| R8 | AI の申告を 1 回で採用するか | 1 回で採用(ただし新世代の最初のジョブの申告は見送る) | 2 回続いたら採用 |
| R9 | 引き継ぎ書の保存先 | DB だけ(画面と API で見られる) | 作業ディレクトリにも `HANDOFF.md` として書く(人も CLI も読める。ただし作業ディレクトリを汚す) |

---

## 13. 未検証の前提(`docs/open-questions.md` に足す)

| # | 前提 | 扱い |
| --- | --- | --- |
| U-S1 | Claude Code のセッションは作業ディレクトリ(カレントディレクトリ)ごとに保存され、別のディレクトリからは `--resume` できない | レーンを作業ディレクトリに固定することで避ける。実機で確かめる |
| U-S2 | セッションが無いときの両 CLI のエラー文言と終了コード | 設定の `session_not_found_patterns` で差し替え可能にする。実機で存在しないIDを再開して確かめる |
| U-S3 | Claude の結果 JSON の `usage`、Codex の `turn.completed.usage` の入力トークン数が、そのセッションのコンテキストの大きさを表すか(キャッシュ分の扱い、自動の要約の後の値) | しきい値は既定で無効。記録だけ行う |
| U-S4 | 中断された試行(プロセスツリーを止めた)の後でも、履歴ファイルが壊れずに再開できるか | 失敗したら §8.1 / 通常の再試行で扱う。実機でタイムアウトさせて確かめる |
| U-S5 | Codex の `exec resume` で、作業ディレクトリが違っても再開できるか(セッションの保存先がディレクトリによらない) | Codex でもレーンを作業ディレクトリに固定する(安全側)。確認できれば緩めてよい |

---

## 14. テスト方針

AGENTS.md のとおり TDD で進める。実在の CLI やネットワークには依存させない(偽の CLI `internal/worker/fakecli_test.go` を使う)。

| 層 | テスト |
| --- | --- |
| `internal/store` | マイグレーション 0005(既存 DB に適用して、既存のジョブが変わらないこと)。レーンの自動作成と競合、`lane_mismatch`。claim の遅延束縛(世代のID有無で new / resume、前文の保存)。§6.4 の各条件(同じレーンの 2 本目を返さない、先着順、`rotating` 中は引き継ぎジョブだけ、`blocked` は返さない、ワークフローの割り込み防止、`features` なしのワーカーに渡さない)。世代のIDの記録(heartbeat / complete / fail、失敗時も)。申告による切り替え、見送り(最初のジョブ、回数の上限)。引き継ぎジョブの作成・成功・`dead`・取り消し。`session_not_found` の 1 回目(再試行)、2 回目(`lost` と切り替え / `block`)、実行先の不一致(`binding_mismatch`)。手動の rotate / unblock / close と状態ごとの 409。`session_events` の追記専用。fix がレーンを引き継ぎ、切り替え後は新世代で走ること。明示の resume のレーンへの組み込み |
| `internal/api` | `POST /jobs` の `session` の検証(`mode=resume` との同時指定、書式)。`/sessions` の各エンドポイントとスコープ(`jobs:create` または `jobs:propose` が無いと 403、`jobs:read` で読める)。claim の `features`。`result.session_signal` / `usage` の受け付け。古い形の本文が今までどおり通ること |
| `internal/adapter` | `session_not_found` の分類(Claude / Codex、パターンの差し替え)。Claude の `usage` の読み取り |
| `internal/worker` | 前文がプロンプトの先頭(ワーカーの見出し行の後)に付くこと。申告の指示が付く条件(レーンのジョブ、スキーマ無し、引き継ぎジョブ以外)。最終行の `AJQ-SESSION-ROTATE` の読み取りと、`result.text` からの除去。書式違いは無視。e2e(偽の CLI): 同じレーンに 3 件 → 1 件目 new、2・3 件目が同じIDで resume、同時に走らない。申告 → 引き継ぎジョブ → 次のジョブが new で前文付き。存在しないIDの resume → 2 回で新世代 |
| 画面(`ui.test.js`) | セッション一覧と詳細の描画、権限によるボタンの出し分け、新規ジョブ画面のレーン選択 |

確認コマンド(完了前にすべて): `gofmt -l .`、`go vet ./...`、`go test -race ./...`、`GOOS=windows go vet ./...`。

---

## 15. 受け入れ条件(実装の単位ごと)

実装は次の順に、それぞれ確認コマンドが通る状態でコミットできる単位に分ける。

### S1. スキーマとストア

- [ ] `0005_sessions.sql` が `session_lanes`、`agent_sessions`、`session_events`(UPDATE / DELETE をトリガーで拒否)を作り、`jobs` に `lane_id`、`generation_id`、`lane_op`、`session_preamble` を足す。既存の DB に適用しても既存の行が変わらない(テストで確認)。
- [ ] `UNIQUE (project, agent, role)`、`UNIQUE (lane_id, generation)`、`UNIQUE (agent, agent_session_id) WHERE agent_session_id IS NOT NULL` がある。
- [ ] `store` に、レーンの作成(または既存の取得)、取得、一覧、憲章と policy の更新、close の関数がある。作成時に第 1 世代(`pending`、`initial`)と `lane_created` / `generation_started` イベントを書く。
- [ ] `project` / `role` の書式と、`charter` の長さを検証する。

### S2. 登録と claim

- [ ] `POST /jobs` が `session: {project, role, charter}` を受け付ける。無ければレーンを作り、あれば `target_worker` / `workdir` を補完・検証する(違えば 400 `lane_mismatch`、`closed` なら 409 `lane_closed`)。`mode=resume` / `agent_session_id` との同時指定は 400。
- [ ] `mode=resume` で、`active` / `pending` の世代に属するIDを指定したジョブに `lane_id` が付く。
- [ ] claim の本文の `features` を受け付け、`session_lanes` を名乗らないワーカーにはレーンのジョブを返さない。
- [ ] claim がレーンのジョブについて §6.1 の 1〜5 を行う(`mode` / `agent_session_id` / `generation_id` / `session_preamble` の設定、`session_bound` イベント)。
- [ ] §6.4 の 1〜6 の条件が claim に入っている。それぞれ個別のテストがある。
- [ ] heartbeat / complete / fail で報告されたセッションIDを世代に記録し、`pending` → `active` にする。違うIDなら上書きしてイベントに前後を残す。
- [ ] レーンのジョブの成功で `job_count`、`last_used_at`、`last_input_tokens` を更新し、`consecutive_failures` を 0 にする。失敗で `consecutive_failures` を増やす。試行が終わるたびに世代の `last_end` を更新する(リース切れと取り消しでも)。

### S3. ワーカーとアダプタ

- [ ] claim に `features: ["session_lanes"]` を付ける。
- [ ] `session_preamble` があれば、見出し行の後、依頼本文の前に入れる。
- [ ] レーンのジョブ(`lane_op` が無く、`output_schema` が無い)に §6.2 の指示を付ける。最終メッセージの最後の行の `AJQ-SESSION-ROTATE: {...}` を読み、`result.session_signal` に入れ、`result.text` から取り除く。`reason` が列挙外、JSON が壊れている、最後の行でない場合は無視する。
- [ ] resume の失敗を `session_not_found` に分類する(設定の `session_not_found_patterns`、既定は §8.1。`UNVERIFIED:` コメントを付ける)。`store` の `error_class` の一覧と design.md に足す。
- [ ] Claude の結果 JSON の `usage` と Codex の `usage` から `result.usage` を作る(取れなければ省く)。

### S4. 切り替え

- [ ] complete / fail の中で §6.3 の判定を行い、条件を満たせば `rotation_request` を保存して `rotation_requested` を書く。見送りは `rotation_suppressed`。
- [ ] レーンに `running` のジョブが無く、要求が保留されていれば `rotating` にして §7.2 の引き継ぎジョブを作る(冪等キー `<lane_id>:handoff:<n>`)。旧世代が再開できなければ、ジョブを作らずに digest で新世代を作る。
- [ ] 引き継ぎジョブの成功で、§7.3 の `handoff_json`(`source=agent`)を持つ新世代(`pending`)を作り、旧世代を `retired`、レーンを `active` にする。§8.6 の各原因で表のとおりに振る舞う。
- [ ] 新世代の最初のジョブ(`mode=new`)に、引き継ぎ書から組み立てた前文が保存され、ワーカーに渡る。`degraded` なら劣化の注意書きが入る。
- [ ] §8.1 の 1〜4(`binding_mismatch`、`resume_failures`、`lost`、`on_history_lost`)が実装され、テストがある。
- [ ] `max_rotations_per_day` と `min_jobs_before_self_rotate` が効く。
- [ ] 中断された試行・取り消しの後の resume に、§6.1 の 3 の前文が付く。
- [ ] fix がルートの `lane_id` を引き継ぎ、claim のときの現在の世代で実行される。レーンの無いワークフローは今と同じ。

### S5. API と CLI

- [ ] `GET /sessions`、`GET /sessions/{id}`、`GET /sessions/{id}/events`、`POST /sessions`(`adopt_session_id` を含む)、`PUT /sessions/{id}`、`POST /sessions/{id}/rotate`、`/unblock`、`/close` が §4.3 のとおりに動く。読み取りは `jobs:read`、書き込みは `jobs:create` または `jobs:propose`(無ければ 403)。状態に合わない操作は 409。
- [ ] 専用スコープを増やさず、既存の登録権限と実行者を使う。
- [ ] `GET /jobs?lane_id=` が使える。Job の JSON に `lane_id`、`generation_id`、`lane_op`、`session_preamble` が出る。
- [ ] `ajq session list|get|events|rotate|unblock|close` と、`ajq job submit --project --role` がある。

### S6. 画面

- [ ] §11 の「セッション」タブ、レーンの詳細、ジョブ詳細の追加項目、新規ジョブ画面のセッション欄がある。日本語と英語の文言がある。
- [ ] 操作ボタンは `jobs:create` または `jobs:propose` を持つときだけ出る。
- [ ] 「このセッションを続ける」は、レーンのジョブなら同じレーンで登録する。

### S7. 文書

- [ ] §10 の文書と ADR-0010、`docs/open-questions.md` の U-S1〜U-S5、`setup/` の質問票を更新する。
- [ ] `docs/muse-integration.md` に、`session` の書き方(プロジェクト名と役割の付け方)、`blocked` になったときにユーザーに頼むこと、`session` を付けない従来の使い方を書く。

### 全体

- [ ] `session` を付けないジョブの既存のテストが、変更なしですべて通る。
- [ ] `gofmt -l .` が空、`go vet ./...`、`go test -race ./...`、`GOOS=windows go vet ./...` が通る。
- [ ] 実機での確認(フェーズ2): U-S1〜U-S5 を確かめ、結果を `docs/open-questions.md` の「試運転で確認できた事実」に書く。
