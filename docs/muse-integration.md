# Muse 連携ガイド(自分の AI からジョブを依頼する)

Muse のような「自分の AI」を ajq の**依頼主**にして、工程設計 → ジョブ投入 → 完了の検知 → 結果の報告を
AI に任せるための手順と運用ルールです。Muse で実際に回した構成をもとにしています。Muse 以外の AI でも、
SSH でコマンドを実行できるか HTTP を呼べれば、同じ形でつなげます。

- **前半(1〜3)は人間向け**: 一度だけ行う準備です。
- **後半(4〜7)は依頼主の AI 向け**: ジョブを投げるたびに守ることです。AI にこのページを読ませてください。

API の詳細は [api.md](api.md)、状態の意味は [state-machine.md](state-machine.md) を参照してください。

## 構成

```text
[Muse(クラウド)]
     │ SSH(Tailscale 経由。コマンドを実行するだけ)
     ▼
[サーバー: ajq server + ajq CLI]  ← Tailscale の内側だけで待ち受け(例: 100.x.y.z:8080)
     ▲ claim / heartbeat / complete
[ワーカー: 作業用 PC]  ajq worker → claude -p / codex exec
```

- Muse は Tailscale のネットワーク(tailnet)に入り、**サーバーに SSH して `ajq job ...` を実行**します。
  API を直接呼ぶのではなく、サーバー上の `ajq` CLI を使います。API をインターネットに公開する必要はありません。
- 通常の Muse は**ジョブを作って読むだけ**です。承認はユーザーまたは分離した代理承認の処理が行い、取り消しは人間が行います。
- 完了の判定はキューとワーカーが行います。Muse は結果を読んで、次の工程と報告を決めます。

## 1. トークンを用意する(人間)

Muse 専用のトークンを発行し、スコープは `jobs:create` と `jobs:read` だけにします
([ADR-0005](adr/0005-worker-runs-as-everyday-user.md): 自分の AI の依頼は承認なしで実行してよい)。
承認を挟みたい場合は、`jobs:create` の代わりに `jobs:propose` を与えます(登録は常に承認待ちになります)。

```bash
# サーバー上で。値はファイルにだけ書かれ、画面には sha256 だけが出る
ajq token new --out ~/.config/ajq/muse.token
```

表示された sha256 を、サーバーのトークンファイルに足してサーバーを再起動します。

```json
{"name": "muse", "sha256": "<表示された sha256>", "scopes": ["jobs:read", "jobs:create"]}
```

トークンの値は、Muse との会話やログに貼らないでください。Muse には「トークンファイルのパス」だけを教えます。

## 2. SSH の入口を用意する(人間)

Muse の実行環境を tailnet に参加させ、Tailscale 経由でサーバーに SSH できるようにします
(サーバーの sshd に Tailscale の IP で接続しても、Tailscale SSH を使ってもかまいません)。
ログインした後に、次のように実行できるようにします。

```bash
export AJQ_URL=http://<サーバーの Tailscale IP>:8080
export AJQ_TOKEN_FILE=~/.config/ajq/muse.token
ajq job list
```

- Muse 用の SSH 鍵は、Muse 専用にします。必要がなくなったら、その鍵を外すだけで連携を止められます。
- Muse はこの入口でサーバーのシェルを持ちます。サーバーには、Muse に見られて困るものを置かないでください。
- Tailscale ACL を使っている場合、Muse の端末に要るのはサーバーへの SSH(22 番)だけです。
  API のポートやワーカーへの通信は許可しなくてかまいません(ACL の書き方は [operations.md](operations.md))。

### Tailscale を使わない場合

クラウドにいる Muse から届くように、どこかを外に開ける必要があります。開けるのは **SSH だけ**にしてください。

- **SSH だけを公開する(おすすめ)**: Muse はサーバーに SSH して `ajq job` を実行するだけなので、
  API はサーバーの中だけ(`127.0.0.1:8080`、`AJQ_URL=http://127.0.0.1:8080`)で待ち受けたままにできます。
  公開する SSH は鍵認証だけにし、パスワードでのログインは止めます。
- **API を直接公開しない**: API は TLS なしの HTTP で、守りはトークンだけです。インターネットに出さないでください
  (どうしても必要なら、HTTPS のリバースプロキシなど ajq の外での対策が要ります。ajq はそこまで面倒を見ません)。
- **ほかの VPN を使う**: WireGuard などで閉じたネットワークを作るなら、考え方は Tailscale と同じです。

ワーカーもサーバーの API に届く必要があります。サーバーとワーカーが同じマシンなら `127.0.0.1` のままで足ります。
別のマシンなら、同じ LAN の中か VPN の内側に置き、API のポートは外に開けないでください。

## 3. ワーカーとプロジェクトの権限を用意する(人間)

ジョブがワーカーで動くには、次の3つが揃っている必要があります。

1. **作業ディレクトリをワーカーの `allowed_workdirs` に入れる**(`worker.json`)。
   入っていないと `forbidden_workdir` で失敗し、`max_attempts`(既定 3)まで再試行してから `dead` になります。
2. **Claude の権限**: ワーカーは `--allowedTools`(`worker.json` の `claude.allowed_tools`)でツールを絞ります。
   スクリプトの実行や git など、それ以外に要るものは、プロジェクトの `.claude/settings.json` で許可します
   (プロジェクト単位。例: `python` の実行、素材フォルダーの読み取り、`git`)。
3. **Codex の権限**: サンドボックスは、ジョブの `permission` に合わせてワーカーが `--sandbox` で指定します
   (`read_only` → `read-only`、`workspace_write` → `workspace-write`)。
   承認の扱いなどはプロジェクトの `.codex/config.toml` で決めます(実績のある設定: `approval_policy = "never"`)。
   `danger-full-access` と `--dangerously-bypass-approvals-and-sandbox` は、ワーカーが拒否します。

権限が足りずにジョブが止まったときに、Muse が自分で権限を足してよいかは、**持ち主が決めて Muse に伝えます**。
許す場合は「必要な最小範囲だけ」「何を足したかを報告する」を条件にしてください。
ただし、`.claude/settings.json`、`.mcp.json`、`.codex/config.toml`、`.git/hooks` などを**ジョブで**書き換えると、ワーカーはジョブを `protected_path_modified` で止め、人が確かめるまで次のジョブを取りません([運用](operations.md#保護するファイルh-1))。権限の追加は、ジョブを通さずに直接編集してください。

`workspace_write` の承認は、実質的に「そのマシンで普段のユーザーとしてコードを実行させること」の承認です(書いたファイルが、後でサンドボックスの外で動くことがあるため)。外部の依頼主(MCP 参加者など)に `workspace_write` を許す作業場所には、使い捨てのクローンや worktree を使ってください。
ajq はジョブ本文(プロンプト)の内容で権限を上げることはしません。権限は `permission` と上の設定だけで決まります。

## 4. ジョブを投げる(依頼主の AI)

```bash
ajq job submit -f job.json              # ファイルから
ajq job submit -f - < job.json          # 標準入力から
ajq job submit -f job.json -require-approval   # 承認待ちで登録(人間が承認するまで動かない)
```

`job.json` の例:

```json
{
  "idempotency_key": "2026-12-21-analyze-scene-03",
  "title": "シーン3の素材を解析して候補を書き出す",
  "target_worker": "win-worker",
  "kind": "produce",
  "agent": "codex",
  "mode": "new",
  "permission": "workspace_write",
  "workdir": "C:\\work\\project",
  "prompt": "素材フォルダーを解析し、候補を candidates.json に書き出す。...",
  "expected_artifacts": ["candidates.json"],
  "auto_review": false
}
```

守ること:

- **`idempotency_key` は毎回一意にする**。同じ登録者による同じキーの再送は、内容が一致すれば既存のジョブが返り、異なれば 409 になります。
  逆に、同じ作業を誤って2回登録すると、2回分の利用枠を消費します。日付と工程名を入れると衝突しません。
- **`title` に、何をするジョブかを1行で書く**(200文字まで、改行なし)。ブラウザ画面の一覧に出ます。
  プロンプトの書き出しが毎回同じ(「〇〇(ユーザー指示、Muse経由)。」など)だと、title が無いジョブは一覧で見分けにくくなります。
  対象(何編、何幕)と工程(解析、評価、集計)を入れます。
- **ワーカーが2台以上なら `target_worker` は必須**(例: `"target_worker": "win-worker"` = 作業用 PC)。省くと 400(`validation`)になり、メッセージに候補(`表示名 (名前)`)が並ぶ。候補は `GET /workers` でも分かる。ワーカーが1台だけなら省いてよい(サーバーがそのワーカーを入れる)。`workdir` は、そのワーカーの `allowed_workdirs` の中にする(外だと実行されずに待ち続ける)。
  作業ディレクトリは1台のマシンにしか無いので、別のワーカーが claim すると `forbidden_workdir` で失敗します。
  ワーカー名と表示名は `GET /workers`(または画面の新規ジョブの「実行環境」)で確かめます。
- **`auto_review` は `false` を基本にする**。成果物が多いと、自動レビューのプロンプトが長くなりすぎて
  CLI の起動に失敗したことがあります(Windows のコマンドライン長の上限。[open-questions.md](open-questions.md) の U11)。
  代わりに、評価の工程を自分で投げて、それをレビューとして扱います。
- **大きな変更や、消してはいけないファイルが関わる `workspace_write` は `require_approval: true`** で登録し、
  人間の承認を待ちます。
- **`expected_artifacts` を必ず書く**。成果物が無ければ `artifact_missing` で失敗扱いになり、
  「何もせずに成功」を防げます。構造化した結果がほしいときは `output_schema` も使います。

## 5. 完了を検知する(依頼主の AI)

サーバーで `--idle-escalation` を有効にし、ジョブに project を付けた場合、オーケストレーターは `ajq escalation list --state open --forwarded false` で `project_idle` を確認できる。成果物を確認し、次のいずれかで応答する。

- 同じ project に次のジョブを登録してから `ajq escalation resolve ID --action close --outcome next`。すでに終了していたら 409 になるので状況を再確認する。
- 完了なら `ajq escalation resolve ID --action close --outcome done`。
- 人の判断が要るなら `ajq escalation resolve ID --action forward`。

AI がずっと待ち続けると、その間も利用枠を消費します。Muse では次の形にしています。

- **AI を使わない小さなスクリプト(フック)が、2分ごとに `ajq job list` を確認する**。
- ジョブが**終了状態**(`succeeded`、`dead`、`cancelled`)になったときだけ AI を起こし、
  結果を読んで次の工程の投入と報告をさせる。`dead` も必ず拾ってください。
- 1つのジョブの経過は `ajq job get <id>` と `ajq job events <id>` で読めます。

## 6. 結果を確かめる(依頼主の AI)

**`succeeded` は「作業が終わった」ことの保証ではありません。** ajq が判定するのは、終了コード、CLI の構造化された結果、
`expected_artifacts` の有無、`output_schema` の検証までです。たとえば権限不足で途中までしかできなかったのに、
CLI が正常に終わったために `succeeded` になったことがあります。

- 成果物の中身と、エージェントの最終メッセージ(`result.text`)を読んで、本当に終わったかを確かめます。
- 終わっていなければ、原因(権限、作業ディレクトリ、指示の不足)を分けて、直してから投げ直します。

## 7. 役割分担とつまずきやすい点(実績から)

Muse での実績では、次の分担がうまくいきました。

| 担当 | 向いていたこと |
| --- | --- |
| Codex | 解析ツールの実行、素材の読み取り、候補の生成。サンドボックスの中で素直に動き、権限で止まりにくい |
| Claude | 評価、判定スクリプトの改善、コミット、生成物の作成、報告書。指示の意図の汲み取りが良い |
| Muse(依頼主) | 工程の設計、ジョブの投入、結果の要約と報告、人間の判断が要る事項の切り分け、(許された範囲で)権限の追加 |

つまずきやすい点:

- **Claude のターン上限**: 候補や画像が多い評価では、ターン上限(既定 30。`worker.json` の `claude.max_turns`)に当たります。
  1件ずつ調べさせるのではなく、まとめて集計するスクリプトを作らせて、それを実行させると回避できます。
- **作業ディレクトリの登録漏れ**: `forbidden_workdir` は設定の問題なので、再試行しても直りません。
  `dead` になるまで待たずに、人間に `allowed_workdirs` への追加を頼んでください。
- **通常の Muse のトークン**: 承認・取り消しは 403 になります。止めたいジョブは人間に取り消しを頼みます。
- **完了の通知はフックだけ**: メールなどでの完了通知は、ajq には無い機能です。

## 投入時の tier

**機械的作業は light、判断作業は deep、迷ったら省略**(standard 相当)。
例えば定型集計は `"tier":"light"`、設計判断は `"tier":"deep"` をジョブ JSON に加えます。
実モデル名は通常サーバーに任せ、例外時だけ `model` で直接指定します。
review は最低 standard、fix は元の tier に戻ります。Muse に表の編集権限は不要です。

## 継続する依頼

同じ作業を続けるときはジョブに `"session":{"project":"video-x","role":"editor"}` を付ける。project は案件ごと、role は同じ担当で履歴を分けたい役割ごとに固定する。どちらも英小文字か数字で始め、英小文字・数字・ピリオド・ハイフン・アンダースコアで64文字以内。role の既定は main。
初回に workdir と実行先を指定する。次回から同じ agent と project、role で依頼すれば実行先と履歴を引き継ぐ。mode=resume と ID の手入力は不要。独立した依頼は従来どおり session を省いて new で送る。

待ちが長ければ GET /sessions/{id} を確認する。blocked なら lane_id、blocked_reason、直近のジョブをユーザーに伝え、再試行か切り替えの判断を頼む。別レーンに重複登録しない。劣化した引き継ぎでは成果物と未完了の作業を再確認する。

## オーケストレーターとして使う(ADR-0015)

自分の AI をオーケストレーターにすると、キューの上申(dead、使用量の上限、レビューの要判断)を受け取って、次のジョブを積めます。

1. **ユーザー**:tokens.json で、その AI のトークンに `"role": "orchestrator"` を足し、サーバーを再起動します。`ajq whoami` 相当の `GET /whoami` に `"role": "orchestrator"` が出れば有効です。
2. **AI**:定期的に(例:cron で 5 分ごと)`ajq escalation list --state open --forwarded false --after <前回の最大 ID>` を実行します。
3. **AI**:1 件ずつ片付けます。
   - 作り直し・分割・担当の変更で済むなら、新しいジョブを積んでから `ajq escalation resolve <ID> --action close --note <短い理由>`。
   - ユーザーの判断が要るもの(範囲外の作業、push、`dirty_overlap`、`protected_path_modified`、`permission_denied`、同じ原因の繰り返し)は `--action forward`。Webhook を設定していれば、ユーザーに通知が届きます。
   - `budget_exceeded` はワークフローの予算(実行時間・claim の回数・同じ原因で失敗したジョブの数)を使い切ったもの。`detail.limit` が `same_cause` なら同じ原因の繰り返しとして forward、それ以外は分割して積み直すか forward します。
   - ジョブが暴走していると判断したら、キルスイッチ(`POST /killswitch {"engaged":true}`)で全体を止めます。キュー全体の `kill_switch` 上申が作られ、Webhook が設定されていればユーザーに自動で通知されます。解除はユーザーだけができます([運用](operations.md#キルスイッチ))。
4. 書き込みジョブの変更をワーカーにコミットさせたいときは、`ajq job submit --commit`(`ops: ["commit"]`)を使います。push はユーザーに頼まれたときだけ `--push` で積みます(承認は持ち主だけ)。

役割を与えても、承認の権限は増えません。上申の詳細には自由文が入らないので、MCP 由来のジョブの上申も読めます(本文は従来どおり読めません)。

## 代理承認の運用(R2・R17)

初期の段階 0 ではユーザーが全件を承認し、承認用の `muse-approver` は `jobs:read` で通知だけを行います。
段階 1 ではユーザーがこのトークンに `jobs:approve` と `approve_limits` を付け、承認の処理に
上限内の `read_only` ジョブの自動承認を委ねます。`workspace_write` の承認と取り消しは引き続き人間が行います。
M1c・設計書 §5.5、承認環境の分離と M7 の確認、専用ワーカー環境(R16)がそろってからユーザーが切り替えます。
専用ワーカーには公開してよい入力だけを置き、ホーム・他案件・認証情報のマウントと不要な外向き通信を遮断します。
上限と段階の変更はユーザーが管理し、承認の処理は変更できません。
条件の詳細は [ゲートウェイ設計 §6.3〜6.5](mcp-gateway-design.md#64-導入段階) と [ADR-0012](adr/0012-delegated-approval.md) を参照してください。

### 代理承認の基準

ユーザーが承認した規則だけを使い、承認時に `--basis auto:<規則名>` と `--reason` を指定します。
初版案 `auto:readonly-v1` では、MCP 参加者による許可済み作業場所の `read_only` 依頼を対象とします。
作業場所の外や認証情報を読む指示、外部に送信・投稿する指示、秘密を結果に含める指示がある場合や、
判断に迷う場合はユーザーに回します。承認理由には適用した基準を記録します。

### 強制コマンドと実行環境の準備(ユーザー)

1. 承認のフックと判定処理を通常の Muse から隔離します。承認環境から通常の鍵・トークン・実行の入口・共有ファイル・SSH agent ソケットへの到達を遮断します。通常の Muse はサーバー側で MCP 参加者のジョブの読み取りを制限する `muse` 名義の資格情報を使います。
2. OpenSSH サーバーに Python 3 と承認用の専用鍵の公開部分を用意します。保護された絶対パスに `scripts/ajq-approve-gate` を実行可能で配置し、次の鍵オプションを付けます。鍵の行、ゲート、CLI、起動環境は管理者が保護し、利用者からの環境変数取り込みを許可しない設定にします。

   ```text
   restrict,command="/usr/local/libexec/ajq-approve-gate" ssh-ed25519 <承認専用の公開鍵>
   ```

3. ゲートの配備コピーで、管理者が固定値 `AJQ`、`URL`、`TOKEN_FILE` を確認します。既定は `/usr/local/bin/ajq`、`http://127.0.0.1:8080`、`/etc/ajq/muse-approver.token` です。tailnet の IP だけで待ち受ける場合は実際の内部接続先に合わせます。トークンファイルは承認専用とし、実行ユーザーの読み取りだけに絞ります。段階 0 のスコープと既存のトークン設定の版を確認する手順は [運用ガイド](operations.md#トークン設定の移行) を参照してください。

ゲートが受け付けるコマンドは次の文法です。空白区切りは半角スペース 1 個、ID は小文字の標準形式 UUID です。
オプションは各 1 回までで、値を別の語に置きます。SSH へはコマンド全体を 1 個の引数として渡します。

```text
ajq job list [--state STATE] [--root ID] [--created-by NAME]
ajq job get ID
ajq job events ID
ajq job events --all [--after EVENT_ID] [--type created,approved,cancelled] [--limit N]
ajq job approve ID --basis auto:readonly-v1 --reason 確認済み checked inputs
```

`STATE` は `awaiting_approval`、`queued`、`running`、`succeeded`、`dead`、`cancelled`、
`NAME` は英数字で始まる英数字・ピリオド・ハイフン・アンダースコア 128 字以内です。
`--type` は上記 3 種の重複しない部分集合、`--after` は非負の 64 ビット符号付き整数、
`--limit` は 1〜1000 の十進数です。規則名は英数字で始まり、英数字・ピリオド・ハイフン・アンダースコアを使います。
`--reason` の後ろは一つの理由です。引用符をコマンド文字列に含めず、英数字または日本語などの文字で始まる
500 字以内の理由を指定します。空白と `_.,:!?/-、。！？` を使用でき、ハイフンで始まる語は拒否されます。

### フックと通知

承認環境で `scripts/ajq-approve-hook` を定期実行します。Linux の Python 3 と OpenSSH クライアントを使います。
専用の SSH 設定に `Host ajq-approver` を作り、接続先・実行ユーザー・承認専用の `IdentityFile` と信頼済みホスト鍵を
指定します。`IdentitiesOnly yes` と `IdentityAgent none` を設定します。

```sh
/path/to/ajq-approve-hook --config /path/to/hook.json \
  --ssh-config /path/to/approver-ssh.conf --state-dir /path/to/private-state
```

状態ディレクトリを事前に用意し、承認のフックだけに書き込みを許可します。次はユーザーが管理する設定例です。

```json
{
  "ui_url": "https://ajq.example/ui/",
  "requesters": {"mcp-example": "参加者の表示名"},
  "workdirs": {"/srv/example": "作業場所の表示名"},
  "rules": ["auto:readonly-v1"]
}
```

通知先は状態ディレクトリの `notifications/` です。ユーザーの閲覧経路にはこの受信箱の読み取りを許可します。
フックは承認待ちの作成・承認・取り消しをイベント ID 順に処理し、通知を `<イベント ID>.json` として確定してから
`cursor` を保存します。停止や配信エラーの後は同じ状態ディレクトリで再実行します。
通知の確定直後に止まった場合も、既存の通知を使って位置を進めます。
通知を移動・削除する運用では、保存済みの `cursor` 以下の ID だけを対象とします。
受信箱から別の配送先へ連携する場合も、イベント ID を重複除去キーにします。
初回はイベント ID 0 から読み始めるので、過去分も通知対象です。

R17 に従い、通知には ID、詳細画面のリンク、イベントと状態、時刻、設定済み表示名、列挙値の担当・permission・tier、
承認根拠の種類を載せます。自動承認には画面から取り消す案内を添えます。
外部依頼のタイトル・プロンプト・理由・結果・要約は通知に載せず、必要な本文はユーザーが専用画面で読みます。
通常の Muse に通知を中継する場合は、ID・列挙した状態・件数だけを渡します。

### MCP 参加者の依頼と公開の境界

段階0ではユーザーだけが実行を承認します。段階1に移るには隔離の確認とユーザーによる規則・approve_limits の有効化が必要です。コネクタの確認操作や依頼本文は承認根拠にしません。外部の文面を通常の Muse の登録経路へ転送したり、代理で再登録したりしません。

実行承認は結果の公開を許可しません。接続コード・client_secret の作成と入力、宛先と試行を確認した写しの作成・公開は [ユーザーのローカル操作](operations.md#mcp-ゲートウェイの運用)です。承認処理にはゲートウェイの DB や資格情報へのアクセスを与えません。
