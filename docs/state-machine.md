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
| → `awaiting_approval` | 登録 | `require_approval=true`、または `jobs:propose` だけを持つトークン |
| → `queued` | 登録 | 上記以外 |
| `awaiting_approval` → `queued` | `POST /jobs/{id}/approve` | `jobs:approve` |
| `queued` → `running` | `POST /jobs/claim` | `not_before` を過ぎている、担当が一時停止中でない、固定先のワーカーである、同じセッションが実行中でない |
| `running` → `succeeded` | complete | リースを持つ試行から、期限内 |
| `running` → `queued` | fail | `attempt < max_attempts`。`not_before = now + 30s × 2^(attempt-1)`(上限 10 分) |
| `running` → `queued` | fail(`rate_limited`) | 試行を消費しない(`max_attempts+1`)。担当を一時停止し、明けるまで待つ |
| `running` → `queued` | fail(`session_busy`) | 試行を消費しない。30 秒待つ |
| `running` → `dead` | fail | `attempt ≥ max_attempts` |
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
