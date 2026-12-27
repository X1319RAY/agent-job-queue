# 状態遷移

実装: `internal/store/jobs.go`(ジョブの状態)、`internal/store/workflow.go`(レビューの状態)。
テスト: `internal/store/store_test.go`、`internal/store/workflow_test.go`。

## ジョブの状態(`jobs.state`)

```text
                 approve
awaiting_approval ──────► queued ◄────────────────────────────┐
                            │ claim(attempt+1、リース取得)    │
                            ▼                                  │
                         running ──── complete ───► succeeded  │
                            │                                  │
                            ├── fail ── attempt < max ─────────┤(not_before = バックオフ)
                            │        └─ attempt ≥ max ──► dead │
                            │                                  │
                            └── リース期限切れ ─ attempt < max ─┘
                                             └─ attempt ≥ max ──► dead

いつでも(succeeded / dead / cancelled 以外)── cancel ──► cancelled
```

| 遷移 | 契機 | 条件 |
| --- | --- | --- |
| → `awaiting_approval` | 登録 | `require_approval=true`、`jobs:propose` だけを持つトークン、または他人の CLI セッションやレーンを続けるジョブ(持ち主を除く。[API 仕様](api.md)の `POST /jobs`) |
| → `queued` | 登録 | 上記以外 |
| `awaiting_approval` → `queued` | `POST /jobs/{id}/approve` | `jobs:approve` |
| `queued` → `running` | `POST /jobs/claim` | キルスイッチが入っていない、`not_before` を過ぎている、担当が一時停止中でない、固定先のワーカーである、同じセッションが実行中でない、ワークフローの予算が残っている |
| `queued` → `dead` | `POST /jobs/claim` | ワークフローの実行時間か claim の回数の予算を使い切った(`error_class=budget_exceeded`。上申 `budget_exceeded`) |
| `running` → `succeeded` | complete | リースを持つ試行から、期限内 |
| `running` → `queued` | fail | `attempt < max_attempts`。`not_before = now + 30s × 2^(attempt-1)`(上限 10 分) |
| `running` → `queued` | fail(`rate_limited`) | 試行を消費しない(`max_attempts+1`)。担当を一時停止し、明けるまで待つ。同じジョブで `MaxRateLimitRequeues`(5)回を超えたら `rate_limit_exhausted` に置き換え、通常の失敗として扱う |
| `running` → `queued` | fail(`session_busy`) | 試行を消費しない。30 秒待つ |
| `running` → `dead` | fail | `attempt ≥ max_attempts`、または `error_class` が `protected_path_modified`・`dirty_overlap`・`permission_denied`(再試行しない)、またはワークフローで同じ原因で失敗した別のジョブの数(同じジョブの再試行は 1 つ)が予算に達した(上申 `budget_exceeded`) |
| `running` → `cancelled` | `POST /killswitch {"engaged":true}` | 実行中のジョブをすべて取り消す |
| `running` → `queued` / `dead` | リース期限切れ(claim 時、または `ajq reap`) | `attempt` と `max_attempts` の比較による |
| 終了していない状態 → `cancelled` | `POST /jobs/{id}/cancel` | ルートを取り消すと、終わっていない子ジョブも取り消す |

`succeeded`、`dead`、`cancelled` は終端。

仕様案との違い:
- `failed` は保存しない(fail を受けた時点で `queued` か `dead` に移す)。記録は `job_events` の `failed` イベント。
- `approved` / `changes_requested` / `escalated` は、ジョブの状態ではなくワークフローの状態(下記)。

## ワークフローの状態(ルートジョブの `review_status`)

```text
produce succeeded ──► pending ──(review: approved)──────────────► approved
                        ▲  │
                        │  ├─(review: changes_requested、round < N、指摘が前回と違う)
                        │  │        ──► changes_requested ── fix を作る
                        │  │                                     │
                        └──┼──────────── fix succeeded ──────────┘(次の round の review を作る)
                           │
                           ├─(round ≥ N)───────────────┐
                           ├─(blocked)──────────────────┤
                           ├─(前回と同じ指摘)────────────┼──► escalated(人間に渡す)
                           ├─(出力が読めない)────────────┤
                           └─(子ジョブが dead / cancelled)┘
```

- N は `max_review_rounds`(既定 2)。review の round は 1 から数える。
  N=2 の場合: review1 changes → fix1 → review2 changes → escalated。
- `auto_review=false` の produce は `review_status` が空のまま。この場合の「合格」は、ワーカーの検証(成果物とスキーマ)を通って `succeeded` になったこと。
- `approved` と `escalated` は終端(以後は変わらない)。

## レーンと世代

- 作成時は active で第1世代は pending。ID の報告で世代は active になる。既存履歴の取り込みでは最初から active。
- 切り替え要求は実行終了まで保留する。rotating で要約が終わると旧世代を retired にし、新世代を pending で作ってレーンを active に戻す。記録だけの引き継ぎは要約を省く。
- 同じ実行先で session_not_found が2回続くと旧世代を lost にし、既定では劣化を明示して切り替える。履歴消失時の設定が block、実行先不一致、自動切り替え上限到達、引き継ぎ取り消しの場合は blocked。待ちジョブは保持する。
- blocked は理由付きの retry（同世代）か rotate（次世代）で解除する。待機・実行・審査中の処理がない active / blocked は close で終端の closed にできる。

## プロジェクトの上申

サーバーの周期判定で、前回の上申以降に終了したジョブがあり、最後の終了から既定 3 分が経つと、プロジェクトごとに開いた `project_idle` を 1 件まで作る。承認待ち・待機中・実行中のジョブ、ジョブの未解決の上申、キルスイッチ、完了指定のいずれかがあれば作らない。ジョブの状態は変えない。

`next` で回数を増やし、`done` で次の登録まで完了にする。`forward` は開いたまま人に渡す。持ち主の承認・上申の close、オーケストレーター以外によるジョブ登録で回数を 0 に戻す。[ADR-0021](adr/0021-project-idle-escalation.md)
