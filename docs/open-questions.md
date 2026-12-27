# 未決定事項・未検証事実・次フェーズの検証項目

コード中の `UNVERIFIED:` コメントは、このページの項目に対応します。

## 未検証の事実(実装の前提にしているもの)

| # | 事実 | 実装での扱い | 場所 |
| --- | --- | --- | --- |
| U1 | Claude の `-p` での Stop フックの挙動 | 使っていない。完了は終了コードと `is_error` だけで判定 | — |
| U2 | 利用上限に達したときの、Claude と Codex の正確なエラー文言 | 正規表現(`usage limit`、`rate limit`、`429`、`quota exceeded`)で検知。設定の `rate_limit_patterns` で差し替え可能。照合するのは CLI のエラー(stderr など)だけで、モデルの応答は見ない。claude が上限を `result` にだけ書く場合は、通常の失敗(試行を消費する)になる。Codex では利用上限のエラーに `try again at 7:40 PM` があればワーカーのローカル時刻として読み、過去なら翌日と解釈する。この書式とタイムゾーンは実機未確認。解釈できない値や待ち時間が24時間を超える値は既定の休止処理に任せる | `internal/adapter/adapter.go`、`claude.go`、`codex.go`、`agy.go` |
| U3 | Codex の `turn.failed` / `error` イベントのフィールド構成(公式に記載なし) | `error.message`、`message` の順に探し、無ければイベント全体を文字列にする | `internal/adapter/codex.go` |
| U4 | ~~Codex の `thread.started` イベントと `thread_id` フィールド~~ → **確認済み**(下記 C1) | ここからセッションIDを読む。読めなければ fix は `mode=new`(元の依頼を添える)になる | `internal/adapter/codex.go`、`internal/store/workflow.go` |
| U5 | `codex exec resume` で `-c sandbox_mode=...` と `-c sandbox_workspace_write.writable_roots=[...]` が効くか | resume には `--sandbox`、`-C`、`--add-dir` が無いので `-c` で渡している(codex-cli 0.166 の `--help` で確認したのはフラグが無いことだけ) | `internal/adapter/codex.go` |
| U6 | Claude の `--resume` で再開したとき、出力の `session_id` が元と同じか | 出力の `session_id` を毎回記録し、次の fix は最新の値を再開する | `internal/worker/worker.go` |
| U7 | Claude の `-p` で、許可リストに無いツールが自動で拒否されるか | read_only では `--disallowedTools` でも編集系を明示的に拒否している。編集系が使えないことは C6 で確認したが、許可リストに無いツールを呼んだときの拒否そのものは未確認 | `internal/adapter/claude.go` |
| U13 | read_only の Claude から、サブエージェント(Agent / Task ツール)を通じて編集できるか | C6 で Claude は「サブエージェントに渡せば制限を回避できるが、渡さなかった」と答えた。read_only では Agent と Task も `--disallowedTools` に入れ、許可リストからも外す。外した状態で実際に使えなくなるかは未確認 | `internal/adapter/claude.go` |
| U14 | `tailscale serve` の書式(`--bg`、`--https=443`、`status`、`reset`)とプロキシ先の制約(ループバックのみ)、HTTPS 証明書の有効化手順。公式ページを取得できず、記憶に基づく | `docs/operations.md` の「ブラウザ UI を HTTPS で開く」に載せた。手順の前に公式ページ(同節に列挙)で確かめてもらう | `docs/operations.md` |
| U8 | Claude Code にネイティブの JSON スキーマ指定フラグがあるか | 使っていない。スキーマをプロンプトで指示し、ワーカーが検証する | `internal/adapter/claude.go` |
| U9 | ~~サインイン時に自動起動した CLI が、ログイン情報を正しく読めるか~~ → **確認済み**(下記 C7) | スタートアップフォルダーのショートカットで起動する | `docs/operations.md` |
| U10 | Windows で `taskkill /T /F` がプロセスツリー全体を終了できるか | 親が先に終了した孫プロセスは残る可能性がある | `internal/worker/proc_windows.go` |
| U11 | Windows のコマンドライン長の上限(約 32,767 文字)と、Claude のプロンプトを引数で渡すこと | Codex は標準入力で渡すので影響なし。Claude は引数で渡している | `internal/adapter/claude.go` |
| U12 | `claude` が `.cmd` シムの場合の引数のクォート | ネイティブの `claude.exe` を絶対パスで指定することを推奨 | `docs/operations.md` |
| U15 | Codex がプロジェクトの `.codex/config.toml` を読む条件(信頼済みのプロジェクトに限るか)、agy(Gemini 系)がプロジェクトの `.gemini/settings.json` を読むか | 読む前提で、ジョブが変えたら block(`protected_path_modified`)にする。読まないと分かれば warn に下げてよい | `internal/worker/protect.go` |
| U17 | Codex の `models_cache.json`(`$CODEX_HOME` または `~/.codex`)の形式。公開仕様は無く、1台で見た `models[].slug`、`models[].display_name`、`fetched_at` を読む | 読めなければ組み込み候補に戻し、`error` を添えて報告する。一覧は画面の候補にだけ使う | `internal/adapter/models.go` |
| U18 | `agy models` の出力形式と終了コード、ログインしていないときの挙動 | JSON(文字列の配列、`{"models":[...]}`)と1行1モデルのテキストを受け付ける。失敗や20秒の時間切れは組み込み候補(agy は空)に戻す | `internal/adapter/models.go` |
| U19 | agy の `permissions` の `command(<prefix>)` の照合。前方一致は CLI 同梱の automation スキルの例(`command(gh pr list)`)による。allow と deny のどちらが優先か、どれにも当たらないコマンドを print モード(`toolPermission=request-review`)でどう扱うか、`&&`・`\|`・`;` を含む複合コマンドと後続引数をどう照合するかは未確認。端末サンドボックスは AppArmor がユーザー名前空間を制限するホストでは使えない(実機ログで確認)。そのとき権限は `unsandboxed(<コマンド行全体>)` として判定され、`git status -s && git log -n 5` も1つの文字列のまま照合された(実機の会話記録で確認)。前方一致なら `command(git status)` の許可が `git status && rm -rf x` に当たり、先頭が `git` なので `command(rm)` の拒否には当たらない恐れがある。`command(...)` の許可が `unsandboxed(...)` の判定に効くか、別の記法が要るかも未確認 | `agy.allow_commands` は既定で false(`command(*)` を拒否)。true のときだけ workspace_write で許可リストと拒否リストを渡す。read_only は常に `command(*)` を拒否する。有効化する前に、実機で許可・拒否・複合コマンドの挙動を確かめる | `internal/adapter/agy.go` |
| U16 | Claude Code が `acceptEdits` で自分の設定(`.claude/settings*.json`)の編集を別に確認・拒否するか。`--disallowedTools` の `Edit(path)` 形式でパスを拒否できるか | どちらにも頼らず、ワーカーが実行前後のハッシュで検知する(H-1)。拒否できると分かれば、検知に加えて拒否も足せる | `internal/worker/protect.go` |
| U-PD | 配備先の Claude CLI の結果 JSON に終了原因の `api_error_status` が出るか。ツール拒否が直接の終了原因である場合に識別できる専用の項目があるか | [Agent SDK の結果仕様](https://code.claude.com/docs/en/agent-sdk/typescript#sdkresultmessage)に沿い、API の HTTP 403 が明示される場合は再試行しない。`permission_denials` は拒否履歴として保持し、終了原因が特定できない場合は通常の再試行に従う。CLI 実機での出力は未確認 | `internal/adapter/claude.go` |
| U20 | push の印のあるジョブで、Claude に足す許可(`Bash(git push:*)`、`Bash(git tag:*)`、`Bash(gh release:*)`)だけで push・タグ・リリースが通るか。Codex の `-c sandbox_workspace_write.network_access=true` で、サンドボックスの中から git push と gh の認証が通るか | 持ち主の承認を必須にし、そのジョブにだけ許可を足す。最初の実際の push のジョブで確かめる(ADR-0016) | `internal/adapter/claude.go`、`internal/adapter/codex.go` |
| U21 | network の印(ADR-0019)の前提:Codex が、サンドボックス内のコマンドに、ワーカーが入れた環境変数(`GIT_CONFIG_*`、`GH_CONFIG_DIR`)を渡すか(`shell_environment_policy`)。Claude の `-p` で、`--disallowedTools` の `WebFetch`・`WebSearch` が確実に拒否されるか | 渡らなくても、印のない Codex のジョブはネットワークが閉じているので push できない。Claude の書き込みジョブに `Bash` を許可していない構成では、Web のツールのほかに外へ出る経路が無い | `internal/worker/worker.go`(`jobEnv`)、`internal/adapter/claude.go` |

## セッション管理の実機確認項目

| # | 前提 | 扱い |
| --- | --- | --- |
| U-S1 | Claude Code のセッションは作業ディレクトリ(カレントディレクトリ)ごとに保存され、別のディレクトリからは `--resume` できない | レーンを作業ディレクトリに固定することで避ける。実機で確かめる |
| U-S2 | セッションが無いときの両 CLI のエラー文言と終了コード | 設定の `session_not_found_patterns` で差し替え可能にする。実機で存在しないIDを再開して確かめる |
| U-S3 | Claude の結果 JSON の `usage`、Codex の `turn.completed.usage` の入力トークン数が、そのセッションのコンテキストの大きさを表すか(Claude は `input_tokens + cache_read_input_tokens + cache_creation_input_tokens` との比較も候補。自動要約後の値も確認する) | しきい値は既定で無効。記録だけ行う |
| U-S4 | 中断された試行(プロセスツリーを止めた)の後でも、履歴ファイルが壊れずに再開できるか | 失敗したら §8.1 / 通常の再試行で扱う。実機でタイムアウトさせて確かめる |
| U-S5 | Codex の `exec resume` で、作業ディレクトリが違っても再開できるか(セッションの保存先がディレクトリによらない) | Codex でもレーンを作業ディレクトリに固定する(安全側)。確認できれば緩めてよい |

## MCP ゲートウェイの未確認事項

設計: [mcp-gateway-design.md](mcp-gateway-design.md)(M6 まで実装済み、M7 は未実施)。M0 の調査(2026-12-24)の結果を反映した。出典・対象版の詳細は設計書 §11.3。
**全出典の確認日は 2026-12-24(UTC)。** 対象版は同日閲覧した Claude.ai Web カスタムコネクタと ChatGPT Web カスタム MCP(両 Web 製品のビルド番号は公式資料に記載なし)。契約の照合・管理画面の確認・実通信の測定は未実施。
「公式資料に記載なし」の項目は対応可能とみなさず、許可リスト(`allowed_origins`・`allowed_redirect_uris`)は空から始める。接続の許可は M0 の調査完了とは別で、保留のまま。

| # | 状態 | 確認した内容 | 残り・扱い |
| --- | --- | --- | --- |
| U-M1 | 確認済み | MCP の現行版は 2026-07-28(リクエスト単位の版)。両社が提示する版の固定一覧は公式資料に記載なし | **2025-11-25 のみに限定**(採用版・交渉可能な版)。M4 で SDK の対応範囲を制限できることを検証。移行は R21 |
| U-M2 | 確認済み | go-sdk v1.9.1。既定 2026-07-28(2025-11-25 ほかにも対応)。ライセンスは移行中(Apache-2.0 / 再許諾未同意の MIT / 文書 CC-BY-4.0)。Streamable HTTP・Stateless・JSONResponse・認可補助あり | [ADR-0013](adr/0013-mcp-transport.md)で SDK 不採用。認可サーバー・登録・失効は自前 |
| U-M3 | 一部確認、残りは実測 | ChatGPT は streaming HTTP と SSE を明記。Claude は掲載ポリシーが Streamable HTTP 推奨・SSE 許容。私設接続での選択順・フォールバックは公式資料に記載なし | 提供元別に Streamable HTTP 単独で初期化・一覧・呼び出しを実測(後工程)。旧 HTTP+SSE は有効にしない |
| U-M4 | 記載なし(実測が必要) | 両社とも Origin の送信有無・値は公式資料に記載なし。接続元 IP は公開 | `allowed_origins` は空から。未知は 403、欠落時も OAuth 必須。提供元別に実測。IP で認証しない |
| U-M5 | 確認済み(契約は未判定) | Claude.ai: OAuth(CIMD・DCR・事前登録)・API キー・認証なし。redirect は `https://claude.ai/api/mcp/auth_callback`。書き込みは操作ごとの確認設定。Web で書き込みだけに要る追加条件は記載なし | ajq は OAuth のみ。許可リストは空から。先行対象(R19)。契約は実機確認待ち |
| U-M6 | 確認済み(契約は未判定) | ChatGPT: OAuth 2.1(PKCE S256)・認証なし・混在。事前登録・CIMD・DCR。redirect は RFC 9207 の条件で固定 URL か `{callback_id}` 付きかが分かれる(個別 ID の実値は記載なし)。書き込みは既定で確認。Web のフル MCP は Business・Enterprise・Edu で明記、個人プランは記載なし | 同上。固定 URL を使うには AS が RFC 9207 の条件を満たす必要がある(M5) |
| U-M7 | 対応は確認済み、安全な取得は未検証 | 両社が CIMD に対応。仕様は HTTPS 取得・client_id 一致・redirect 照合・SSRF 対策を要求 | **安全な取得方式の検証まで CIMD は実装も広告もしない** |
| U-M8 | 未検証 | Tailscale Funnel が `X-Forwarded-For` を付けるか、クライアントが送った値を**上書き**するか(追記・素通しではないか) | `trust_forwarded_for` は false のまま。このとき全リクエストが `127.0.0.1` に見えるので、送信元ごとの制限は使わず、未認証の経路は全体の上限だけ、有効なアクセストークン付きの `/mcp` は参加者ごとの別枠で数える。接続コードの失敗は登録ごとに数える(設計 §5.2)。Funnel の上書きを実測で確かめてから true にする。`internal/mcpgw/oauth.go` の `sourceKey` |
| U-M9 | 未検証(2026-12-26 の一般化で追加) | 提供元ごとの細部を設定とプロバイダ非依存の扱いで吸収した(設計 §5.2「提供元への対応」)。次は実機で未確認: ChatGPT の固定 callback(`connector_platform_oauth_redirect`)が RFC 9207 対応の AS で実際に選ばれるか / Claude.ai・ChatGPT が authorize と token で送る `resource` の正確な値(末尾 `/` の有無)と、`openid`・`offline_access` など余分な scope を送るか / DCR で要求する `token_endpoint_auth_method` に `none` で応答して受け入れられるか / Claude・ChatGPT 以外(Gemini、Copilot、Mistral など)の callback と登録方式 | 実機の一巡で確かめ、確認できたら §11.3 と `verifiedRedirects` に足す。可変ポートの loopback callback(ネイティブアプリ)と `private_key_jwt` は扱わない |

設計書 §10.3 の R18〜R21 は決定済み。サーバーマシンの専用 UID とシステムサービスを使い、Claude.ai を先行する。ChatGPT はユーザーの実機確認まで無効。SDK の混在ライセンスは許容したが実装は標準ライブラリを採用。2025-11-25 に限定し、移行は別途判断する。R12 により結果はユーザーが公開した写しに限定する。M7 では隔離・承認境界・提案から公開までの一巡を確認する。

## 試運転で確認できた事実

2026-12-22 にローカルのヘルプで Claude Code 2.1.353 の `--session-id` / `--resume`、codex-cli 0.166.0 の `exec resume --output-schema` を確認した。外部送信を伴う会話は実行していない。U-S1〜U-S5 は未確認。


| # | 事実 | 確認した環境 |
| --- | --- | --- |
| C1 | `codex exec --json` の new 実行は `thread.started`(`thread_id` あり)→ `turn.started` → `item.started` / `item.completed`(`item.type` は `agent_message`、`command_execution` など)→ `turn.completed`(`usage` あり)の順にイベントを出す。`thread_id` は UUID | 2026-12-20、Ubuntu 24.04、codex-cli 0.166、段階1の試運転 |
| C2 | `--sandbox workspace-write --add-dir <成果物ディレクトリ>` で、Codex が作業ディレクトリの外の成果物ディレクトリに書き込める | 同上 |
| C3 | Linux 上で、claim → started → completed → 成果物の確定(`attempt-1` → `final`)まで、実際の CLI で一通り動く(約 21 秒) | 同上 |
| C4 | Windows のワーカー(`ajq.exe`、普段のユーザーで手動起動)が、Tailscale 越しに Linux のサーバーから claim し、codex の produce を最後まで処理できる(約 35 秒、`final` に確定、outbox は空) | 2026-12-21、Windows 11、codex-cli 0.172.0、V1 |
| C5 | 同じ Windows のワーカーで、claude の produce → codex の review(`approved`)まで自動で進む。`claude` はネイティブの `claude.exe` を絶対パスで指定した(U12 の `.cmd` 問題は起きない構成) | 2026-12-21、Windows 11、Claude Code 2.1.347、codex-cli 0.172.0、V2 |
| C6 | read_only の claude のジョブ(job 01a29427-ef6b-7d3e-9dce-5df72c09801b)で、ファイルへの追記を頼むと、Claude は「編集・書き込み・シェルのツールが無い」と答え、ツールを呼ばずに終わった(1 ターン)。`--disallowedTools` で編集系が外れていることを確認 | 2026-12-20、Windows 11、Claude Code 2.1.347、systemd 化したサーバー |

| C7 | スタートアップフォルダーのショートカットで、サインイン時に `ajq.exe worker` が起動し(サインインの約 80 秒後、親は explorer.exe)、codex の produce(job 01a29446-6881-72cd-94c4-4e848a76e271)と、claude の produce → codex の review → claude の fix → codex の review まで処理できた。起動直後に Tailscale が上がる前の `poll failed` が 1 回出たが、自動で復旧した。`schtasks /Create /SC ONLOGON` は管理者でない PowerShell では `Access is denied`。その後、ショートカットを `Start-Process -WindowStyle Hidden -RedirectStandardError` で起動する形に変え、ウィンドウ無しで起動してログがファイルに出ることを確かめた(ショートカットを開いて確認。再サインインでの確認はまだ) | 2026-12-21、Windows 11、Claude Code 2.1.347、codex-cli 0.172.0、W7 |
| C8 | 上申の一巡。commit の印のない read_only の claude のジョブ(max_attempts 1、必須の成果物 report.md を作らせない)が `artifact_missing` で dead になり、上申が自動で 1 件立った(詳細は agent、attempt、error_class だけ)。オーケストレーターの AI がその上申を、本文を読めず作り直せないという理由で forward し、Discord の Webhook に通知が 1 回送られた(送信の失敗なし)。立ってから forward まで約 9 分 | 2026-12-27、Ubuntu のサーバーマシンのワーカー、ajq v0.4.0-10 |

Windows 版の CLI での基本の流れは C4・C5、サインイン時の自動起動は C7 で確かめた。read_only の拒否(U7)などは、引き続きフェーズ2で確かめます。

## 未決定事項

| # | 事項 | 現状の暫定 |
| --- | --- | --- |
| D1 | API のバージョン付け(`/v1/` を付けるか) | 仕様どおり `/jobs`。OSS で公開する前に決める |
| D2 | OpenAPI ファイルを置くか | `docs/api.md` だけ。Muse は SSH 越しに `ajq job` を使っているので、今は無くても困らない([muse-integration.md](muse-integration.md)) |
| D3 | 同じ冪等キーで本文が違う登録を、エラーにするか | 既存のジョブを返す(仕様どおり) |
| D4 | ワークフローの子ジョブを、ルートを実行したワーカーに固定すること | 固定する(ルートに `target_worker` があればそこ)。固定先のワーカーがレビュー担当の CLI を持っていないと、ジョブが進まない |
| D5 | リースの期限切れ後(回収前)に届いた complete を受け付けるか | 拒否する(厳格)。ネットワークが長く切れると作業がやり直しになる |
| D6 | 一時停止中の担当を、手動で再開する API | 無い(期限が来れば自動で再開) |
| D7 | 「合格」の判定にレビュー以外(人間の承認など)を加えるか | レビューの approved だけ |
| D8 | 成果物の Google Drive への保存 | 未対応 |
| D9 | README を英語にするか(OSS 公開時) | 日本語 |
| D10 | Windows で Job Object を使うか(`golang.org/x/sys/windows` の依存が増える) | `taskkill /T /F` |
| D11 | リリースの配布を自動にするか(GitHub Actions、GoReleaser など) | `scripts/build-release.sh` で作り、`gh release create` で手で置く |
| D12 | 1つのワーカープロセスで複数ジョブを並行実行するときの上限 | 書き込み(`workspace_write`)は `concurrency`(既定 1)。`read_only` は数えず、別枠の `read_only_concurrency`(既定 8)で暴走だけ防ぐ |
| D13 | `forbidden_workdir` のような、再試行しても直らない失敗を再試行するか | する(`max_attempts` まで再試行してから `dead`)。再試行せずにすぐ `dead` にする案がある(Muse の運用で出た改善候補) |

## フェーズ2の検証項目(Windows 実機)

1. ~~`ajq.exe worker` を普段のユーザーのサインイン時に起動し、`claude` と `codex` がログイン済みの状態で動くこと(U9)~~ → C7 で確認済み。
2. Claude: new(`--session-id`)と resume(`--resume`)で、`is_error`、`session_id` が期待どおり出ること(U6)。
3. Claude: read_only のジョブで、ファイルの編集が実際に拒否されること(U7)。
4. Codex: resume と `--output-schema` が期待どおり動くこと、Windows 版でも C1・C2 が成り立つこと(U5)。
5. Codex: 失敗させたときの `turn.failed` / `error` の実際の形(U3)。
6. 利用上限に達したときの、両 CLI の実際のエラー文言(U2)。`rate_limit_patterns` を見直す。
7. タイムアウトで、CLI とその子プロセス(MCP サーバーなど)がすべて終了すること(U10)。
8. 長いプロンプト(数万文字)を Claude に渡せること(U11)。
9. ネットワークを切った状態で結果が outbox に残り、つながった後に送られること。
10. Tailscale ACL を適用した状態で、ワーカーと管理者の端末からだけ API に届くこと。
11. 成果物ディレクトリの改名(`attempt-<n>` → `final`)が、ウイルス対策ソフトなどにファイルを開かれていても失敗しないか。

## モデル指定の実機確認

Claude のヘルプで --model と --resume、Codex の exec と exec resume のヘルプで --model を確認済み。
UNVERIFIED: 異なるモデルで実セッションを再開した際の履歴維持、モデルの互換性と実際の切替は未確認。
両 CLI でモデルを変えて再開し、前の内容を参照できるか、Claude の model / modelUsage と
Codex JSONL の model が実行モデルを示すかを確認する。指定値だけでは実際の切替を証明できない。

## agy

Antigravity CLI 1.6.4 のサーバーマシンでの一時ジョブで、ファイル認証と `SUCCESS` 応答を確認した。
調査した実行環境では `GEMINI_FORCE_FILE_STORAGE=true` で CLI が
`~/.gemini/antigravity-cli/antigravity-oauth-token` を開いたが、既存の認証ファイルは
`antigravity-oauth-token-unified` だった。既存 HOME が読み取り専用だったため、
書き込み可能な一時 HOME に CLI が探す名前で認証状態を用意すると実行できた。
このファイル名は実機観測に基づく。バージョンや実行環境ごとの互換性、長期運用時の認証更新は未確認。

実機で plan の `write_file` 拒否と accept-edits の作業ディレクトリ内への書き込みを確認した。
一時ジョブの実行環境では端末サンドボックス用のユーザー名前空間の作成が EPERM で失敗した。
作業領域外への編集と端末実行の拒否、Gemini Helium の各 effort、会話再開、
スキーマ出力と成果物保存は引き続き確認する。

自動レビューの失敗ログでは、ヘッドレス実行で `read_file` が拒否され、
`SUCCESS` でも `response` が空だった。`json_schema` には入力スキーマが返っていた。
agy アダプタは本文が空で `denied_actions` がある場合に `permission_denied` を返し、ジョブは再試行されない。
CLI 自身が利用上限を報告した場合は `rate_limited` が優先される。
読み取り専用では `--mode plan` を省き、絶対パスの作業ディレクトリ配下を指定する
`read_file(<workdir>/**)` を許可リストに渡す。自動レビューでは対象の produce または fix の公開済み成果物ディレクトリ(`<artifacts_dir>/<parent_id>/final`)を `--add-dir` でワークスペースに登録する。
従来の `read_file(<成果物ディレクトリ>/**)` では実機で成果物の読み取りが拒否された。
UNVERIFIED: `--add-dir` で成果物を読み取れることと、登録先でも
`write_file(*)` と `command(*)` の拒否が有効なことを実機で確認する。
ルール構文、作業ディレクトリ外にあるレビュー対象の読み取り、パス境界の強制は実機未確認。
`--disable-slash-commands` を指定した一時ジョブで、直下およびサブディレクトリの読み取り、
絶対パス・親ディレクトリ参照・シンボリックリンク経由での作業ディレクトリ外読み取りの拒否、
編集と端末コマンドの拒否を確認する。自動レビューでは対象の成果物を読めることと、他ジョブの成果物や対象ジョブの試行ディレクトリへの読み取りが拒否されることも確認する。
実機でのレビュー完走は未確認。

`command(*)` の拒否で `git ls-files`、`git status && git log`、`go test` が
「Permission denied for unsandboxed(...). Matches user-configured deny rule.」で止まることを、過去の実機の会話記録で確認した。
`agy.allow_commands` を有効にする前に、一時ワークスペースで次を確かめる(U19)。
許可した `git status`・`go test` が通ること、`git push`・`rm`・`curl` が拒否されること、
リストにないコマンドが拒否されるか待ち続けるか、`git status && rm x` のような複合コマンドの扱い。
