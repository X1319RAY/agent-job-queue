# フェーズ1: jobs-api とワーカーの骨組み

## 目的

ベンダーの違う CLI 型 AI エージェントに、依頼 → 作成 → レビュー → 修正 → 報告を回させる「確実に実行されるジョブキュー」の土台を作る。
Windows 実機での実行はフェーズ2。

## 変更内容

- リポジトリの構成を整理した。最初のセットアップで作った `ai_docs/`、`src/`、`tests/`、`scripts/` は、Go の標準的な構成(`cmd/`、`internal/`)と `docs/` に置き換えた。
- 言語: Go の単一バイナリ `ajq`(Reed さんとの相談で、Python から変更)→ [ADR-0001](../adr/0001-go-single-binary.md)
- `internal/store`: SQLite(WAL)のスキーマとマイグレーション。すべての状態遷移を `BEGIN IMMEDIATE` で実行。リースとフェンシング、回収、バックオフ、担当の一時停止、追記専用の `job_events`(トリガーで UPDATE/DELETE を拒否)、レビュー・修正ループ。
- `internal/api`: net/http の API。担当ごとのトークンとスコープ。`lease_owner` は認証したトークンの名前。
- `internal/auth`: SHA-256 ハッシュだけを保存するトークンファイル。
- `internal/adapter`: Claude と Codex のコマンド組み立てと成功判定。危険なフラグの拒否。
- `internal/worker`: claim → 実行 → 判定 → outbox 経由の報告。プロセスツリーの終了(Unix: プロセスグループ、Windows: taskkill)、試行ごとの成果物ディレクトリと確定時の改名、セッションごとの排他ロック、作業ディレクトリの許可リスト。
- `cmd/ajq`: `server`、`reap`、`worker`、`job`、`token`、`version`。
- 文書: `docs/` の要件・設計・状態遷移・API・運用・未決定事項、ADR 4件、systemd ユニットの例、Tailscale ACL の推奨設定、ダミー値のサンプル。`AGENTS.md`、`README.md`、`.gitignore`。

## テスト

実行したコマンドと結果:

```text
$ go mod tidy
$ gofmt -l .                       → 出力なし
$ go vet ./...                     → OK
$ GOOS=windows go vet ./...        → OK
$ GOOS=darwin go vet ./...         → OK
$ GOOS=windows GOARCH=amd64 go build ./cmd/ajq   → OK
$ GOOS=darwin GOARCH=arm64 go build ./cmd/ajq    → OK
$ go test -race -count=1 ./...
ok  internal/adapter  1.0s
ok  internal/api      7.1s
ok  internal/auth     1.0s
ok  internal/store   16.2s
ok  internal/worker  23.9s
$ go test -count=1 -v ./... | grep -c '^--- PASS'   → 63(TestFakeCLI は偽 CLI 用のため SKIP)
$ go test -count=5 ./internal/store/ ./internal/worker/ ./internal/api/   → すべて ok(不安定なテストなし)
```

必須項目とテストの対応:

| 必須項目 | テスト |
| --- | --- |
| 同じ冪等キーでジョブが1件だけ | `TestCreateJobIsIdempotent`、`TestCreateIsIdempotentOverHTTP` |
| 2つのワーカーが同時に claim しても1件だけ | `TestConcurrentClaimHandsOutJobOnce`(別の接続プール = 別プロセス相当を含む16並列)、`TestConcurrentClaimOverHTTP` |
| リースの期限切れでキューに戻る | `TestExpiredLeaseReturnsJobToQueue`、`TestClaimReapsExpiredLeasesItself` |
| 古い試行からの complete を拒否 | `TestStaleAttemptIsRejected`、`TestCompleteAfterLeaseExpiryIsRejected` |
| `max_attempts` で `dead` | `TestFailRetriesThenDead`、`TestLeaseExpiryAtMaxAttemptsIsDead` |
| レビューループが上限で `escalated` | `TestReviewLoopEscalatesAtRoundLimit`、`TestE2EReviewLoopEscalates` |
| 偽 CLI: 成功 | `TestSuccessPromotesArtifacts`、`TestE2EProduceReviewApproved` |
| 偽 CLI: 失敗 | `TestNonzeroExitFails`、`TestCodexTurnFailed` |
| 偽 CLI: タイムアウト | `TestTimeoutKillsProcessTree`(孫プロセスまで終了することを確認) |
| 偽 CLI: `is_error=true` | `TestIsErrorTrueFailsEvenWithSuccessSubtype` |

ほかに、outbox(サーバー停止中に結果を保持し、復旧後に送る)、実行中の取り消し、利用上限での一時停止、スキーマ不一致、成果物の欠落、作業ディレクトリの許可リスト、スコープ、サンプルの設定ファイルが読めることをテストしている。

ビルドしたバイナリでの確認(ダミーのトークンを使用): `server` 起動 → `healthz` → `job submit`(同じキーの2回目でも1件のまま)→ `job list` → 別プロセスの `reap` → 不正なトークンで 401。

## 判断したこと・未解決事項

- 事前に提案して了承を得た内容: `failed` を保存しない、レビューの判定をルートの `review_status` で持つ、リースの回収を claim の中でも行う、リース期限切れも試行として数える、`rate_limited` は試行を消費しない、同じ指摘は issue の id の集合で判定する。
- 実装中に決めたこと:
  - `attempt` はフェンシングに使うので減らさない。試行を消費しない失敗では、代わりに `max_attempts` を1増やす。
  - ワーカーの `lease_owner` はトークンの名前にした(別のワーカーのリースを名乗れない)。
  - ワークフローの子ジョブは、ルートを実行したワーカーに固定する(`pin_worker`)。作業ディレクトリとセッションファイルがそのマシンにあるため。
  - 同じセッションの resume ジョブは、サーバー側でも同時に claim させない(ワーカー側のロックに加えて)。
  - fix で再開するセッションIDが無いときは、元の依頼を添えた `mode=new` にする。
  - 作業ディレクトリの許可リスト(`allowed_workdirs`)を必須にした(ジョブの本文で任意のディレクトリを触らせないため)。
  - 偽の CLI は、テストバイナリ自身を呼び直す Go のヘルパープロセスにした(Windows でもそのまま動くため)。
- TDD の順序: store・API・アダプタはテストを先に書いて失敗を確認した。ワーカー本体は、実装とテストをほぼ同時に書いた。
- 環境: システムの Go 1.22 は古く、SQLite ドライバの要件(Go 1.26 以上)を満たさないので、`GOTOOLCHAIN=auto` で Go 1.26.12 をユーザーのモジュールキャッシュに取得した(システムは変更していない)。
- git: `git init` とリモート(`origin` = `X1319RAY/agent-job-queue`)の登録まで。このマシンには GitHub の認証が無いので、リモートの内容(MIT の LICENSE があるはず)はまだ取得していない。コミットとプッシュは未実施。
- 未決定事項・未検証の事実・フェーズ2の検証項目は [open-questions.md](../open-questions.md)。
