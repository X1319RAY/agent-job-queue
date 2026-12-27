# 手順書: 常時稼働の Linux サーバー + Windows の作業マシン

`topology.kind: server_plus_workers` で、server が Linux、worker が Windows の場合の手順です。
`<...>` は `local/environment.yaml` の値に読み替えてください。各手順の ID を progress に記録します。

> Windows 側の手順は、基本の流れと自動起動まで実機で確認済みです(docs/open-questions.md の C4〜C7)。残りの検証項目があるので、うまくいかない点があれば notes に残してください。

```text
[Linux server]  ajq server(<server.tailscale_ip>:<port>)+ ajq-reap.timer
       ▲  HTTP(Tailscale の内側だけ)
[Windows worker] ajq.exe worker → claude.exe / codex.exe
```

## Linux サーバー(S1〜S6)

### S1. バイナリを用意する
GitHub の Releases から、OS に合うファイル(`ajq_<版>_<os>_<arch>`、Windows は `.exe`)を取ります。
リポジトリが非公開の間は、ブラウザで GitHub にログインしてダウンロードするか、`gh release download --repo X1319RAY/agent-job-queue --pattern '*<os>_<arch>*'` を使います。
`SHA256SUMS` と照らして、ファイルが壊れていないことを確かめます。Go 1.26 以上があれば、`go build -o ajq ./cmd/ajq` でソースからも作れます。
```bash
install -D -m 0755 ajq_<版>_linux_amd64 <server.install_path>
```
確認: `<server.install_path> version`

### S2. ディレクトリ
サーバーは普段使いのユーザーで動かします(専用ユーザーは作りません。[ADR-0005](../docs/adr/0005-worker-runs-as-everyday-user.md))。
`db_path` と `tokens_file` を置くディレクトリを作ります。
確認: 両方のディレクトリが存在し、このユーザーが書き込める。

### S3. トークンファイル
トークンは、それを使うマシンの上で作ります。トークンの値はファイルにだけ書かれ、マシンの外に出しません。
運ぶのは sha256 だけです(秘密ではありません)。作るのは、`ai_operator.may_handle_tokens` が true なら AI、false なら人です。

1. 人(clients)のトークンを、人が `ajq job` を使うマシンで作る。
   ```bash
   ajq token new --out ~/.config/ajq/<client name>.token   # sha256 だけが表示される
   ```
   以後、`ajq job` は `AJQ_TOKEN_FILE=~/.config/ajq/<client name>.token` で使う。
2. worker のトークンは、W4 で worker のマシンの上で作り、sha256 だけをここに持ってくる。
3. AI が、name・sha256・scopes から tokens.json を作る(worker は `["worker"]`、clients は environment.yaml の scopes)。tokens.json のトップレベルに `"version":1` を置く。`jobs:approve` には質問票で明示した所有者の `"approve_unlimited":true` または [代理承認の上限](../docs/api.md) の片方だけを設定する。
   ワーカーが2台以上になると、ジョブの `target_worker` が必須になる(依頼主の AI にも書かせる)。
   worker の sha256 が後から届いたら、追記してサーバーを再起動する。
4. `<server.tokens_file>` に置き、本人だけが読めるようにする(`chmod 600`)。
確認: ファイルに `sha256` 以外の秘密が無いこと。

### S4. systemd のユーザーサービスに登録する
sudo は要りません。
```bash
mkdir -p ~/.config/systemd/user
cp deploy/systemd/ajq-server.service deploy/systemd/ajq-reap.service deploy/systemd/ajq-reap.timer ~/.config/systemd/user/
mkdir -p ~/.config/systemd/user/ajq-server.service.d ~/.config/systemd/user/ajq-reap.service.d
cat > ~/.config/systemd/user/ajq-server.service.d/override.conf <<'CONF'
[Service]
Environment=AJQ_LISTEN=<server.tailscale_ip>:<server.port>
Environment=AJQ_DB=<server.db_path>
Environment=AJQ_TOKENS_FILE=<server.tokens_file>
ExecStart=
ExecStart=<server.install_path> server
CONF
cat > ~/.config/systemd/user/ajq-reap.service.d/override.conf <<'CONF'
[Service]
Environment=AJQ_DB=<server.db_path>
ExecStart=
ExecStart=<server.install_path> reap
CONF
systemctl --user daemon-reload
systemctl --user enable --now ajq-server ajq-reap.timer
loginctl show-user "$USER" -p Linger     # Linger=no なら、人が `sudo loginctl enable-linger "$USER"` を実行する(sudo: 要許可)
```
確認: `systemctl --user is-active ajq-server` が `active`、`systemctl --user list-timers ajq-reap.timer` に次回の実行時刻が出る、`Linger=yes`。

### S5. 待ち受けの確認
```bash
curl -s http://<server.tailscale_ip>:<server.port>/healthz    # {"status":"ok"}
ss -ltn | grep :<server.port>                                 # <server.tailscale_ip>:<port> だけ。0.0.0.0 ではないこと
```

### S6. Tailscale ACL(任意)
tailnet が自分の端末だけなら、ACL で絞らなくてかまいません(docs/operations.md の「Tailscale ACL」)。
絞る場合は、docs/operations.md の例を environment.yaml のマシンに合わせて示し、人が適用します。
AI は ACL を変更しない(`ai_operator.may_edit_firewall_or_acl` が true でも、内容を人に確認してから)。
確認: 「絞らない」か「適用した」かを、人の答えのとおりに記録する。

## Windows ワーカー(W1〜W7)

コマンドは PowerShell で実行します。

### W1. Tailscale とサーバーへの到達
Windows に Tailscale を入れ、同じ tailnet に参加します。
```powershell
tailscale ip -4
curl.exe -s http://<server.tailscale_ip>:<server.port>/healthz
```
確認: `{"status":"ok"}` が返る。

### W2. 実行ユーザーと CLI
1. ワーカーは普段使いのユーザーで動かす(専用ユーザーは作らない。[ADR-0005](../docs/adr/0005-worker-runs-as-everyday-user.md))。
2. そのユーザーで Claude Code と Codex にログイン済みであることを確かめる(まだなら人がログインする)。
3. 場所を調べ、environment.yaml の `agents.*.path` に `.exe` の絶対パスを書く。
```powershell
where.exe claude
where.exe codex
claude --version
codex --version
```
確認: どちらも `.exe` が見つかり、バージョンが表示される。`.cmd` しか無い場合は止まって報告する(open-questions U12)。

### W3. ajq.exe を置く
GitHub の Releases から `ajq_<版>_windows_amd64.exe` を取り、`<install_dir>\ajq.exe` として置きます(取り方は S1 と同じ)。
更新するときは、新しい版を `<install_dir>\ajq-new.exe` として置き、`scripts/update-worker.ps1 -Dir <install_dir>` を実行します(待機・停止・置き換え・起動・失敗時の巻き戻しをまとめて行います。[operations.md](../docs/operations.md#ワーカーwindows))。サーバーを先に更新します。
確認: `<install_dir>\ajq.exe version`

### W4. ディレクトリとトークンファイル
```powershell
New-Item -ItemType Directory -Force <data_dir>, <artifacts_dir>
foreach ($d in <allowed_workdirs>) { New-Item -ItemType Directory -Force $d }
```
トークンは、この Windows の上で作ります(`may_handle_tokens` が true なら AI、false なら人)。
```powershell
<install_dir>\ajq.exe token new --out <token_file>     # sha256 だけが表示される
icacls <token_file> /inheritance:r /grant:r "$($env:USERNAME):R"
```
表示された sha256 を、サーバー側の S3 の手順で tokens.json に加え、サーバーを再起動します(sha256 は秘密ではないので、チャットなどで運んでかまいません)。
確認: `icacls <token_file>` に本人以外が出ない。サーバーの再起動後、W6 で claim できる。

### W5. worker.json を作る
AI が environment.yaml の値から `<config_file>` を作ります(書式は examples/worker.example.json)。
- `server_url`: `http://<server.tailscale_ip>:<server.port>`
- `agents`: enabled の CLI だけ。`command` には W2 で調べた `.exe` の絶対パス
- `allowed_workdirs`、`data_dir`、`artifacts_dir`、`token_file`、`concurrency`、`read_only_concurrency`、`timeout_seconds`、`codex.skip_git_repo_check`

確認: `extra_args` に危険なフラグが無いこと。W6 の起動でエラーが出ないこと。

### W6. 手で起動する
```powershell
<install_dir>\ajq.exe worker --config <config_file>
```
確認: `worker started` が出て、エラーが続かない(サーバー側で `ajq job list` が使えること)。下の「動作確認」V1 をこの状態で行う。

### W7. サインイン時に起動する(V1 が通ってから)
普段のユーザー(`<run_as_user>`)のスタートアップフォルダーにショートカットを置きます。管理者権限は要りません。
ショートカットは PowerShell の `Start-Process` で `ajq.exe` をウィンドウ無しで起動し、ワーカーのログ(標準エラー)を `<data_dir>\worker-<起動日時>.log` に書きます。
W6 で手動起動したワーカーは、先に止めておきます。
```powershell
$lnk = (New-Object -ComObject WScript.Shell).CreateShortcut((Join-Path ([Environment]::GetFolderPath('Startup')) 'ajq-worker.lnk'))
$lnk.TargetPath = "$env:SystemRoot\System32\WindowsPowerShell\v1.0\powershell.exe"
$lnk.Arguments = '-NoProfile -WindowStyle Hidden -Command "Start-Process -FilePath ''<install_dir>\ajq.exe'' -ArgumentList ''worker'',''--config'',''<config_file>'' -WorkingDirectory ''<install_dir>'' -WindowStyle Hidden -RedirectStandardError (''<data_dir>\worker-'' + (Get-Date -Format ''yyyyMMdd-HHmmss'') + ''.log'') -RedirectStandardOutput ''<data_dir>\worker-stdout.log''"'
$lnk.WorkingDirectory = '<install_dir>'
$lnk.WindowStyle = 7   # 起動用の PowerShell を最小化で開く(すぐ終わる)
$lnk.Save()
```
- 実行する前に、ショートカットの作成先(スタートアップフォルダー)を人に確認する(サインイン時の動作を変える設定のため)。
- AI のアプリから %APPDATA% に直接書くと、アプリ専用の場所に置かれて Windows から見えないことがある。人のターミナル(アプリの外の PowerShell)で実行する。
- タスクスケジューラー(`schtasks /Create /SC ONLOGON`)は、管理者でない PowerShell では `Access is denied` になる(2026-12-21 に確認)。管理者で登録できる場合は、それでもよい。

確認: サインインし直した後、`ajq.exe worker` のプロセスがあり、ログファイルに `worker started` が出て、V1 と同じジョブをもう一度処理できる(open-questions U9 → C7)。
- 起動はサインインから 1〜2 分遅れる(Windows がスタートアップのアプリを遅らせるため)。起動直後は Tailscale が上がっておらず `poll failed` が出ることがあるが、ワーカーは再試行して復旧する。
- ワーカーのウィンドウは出ない(サインイン時に PowerShell が一瞬だけ最小化で開いて閉じる)。ログは `<data_dir>\worker-<起動日時>.log` に出る。起動のたびに新しいファイルができるので、古いものは手で消す。
- 止めるときは、ジョブを処理中でないことを確かめてから `Stop-Process -Name ajq` で止める。手で起動し直すときは、ショートカットを開く(`Start-Process <スタートアップフォルダー>\ajq-worker.lnk`)。
- コンソールのウィンドウを出して起動した場合、ウィンドウの中をクリックすると選択モード(題に「選択」と付く)になり、ログを書く時点でワーカーが止まる。Esc で解除する。

## 動作確認(V1〜V2)

サーバー側で、人のトークンを使って行います(`export AJQ_URL=http://<server.tailscale_ip>:<port> AJQ_TOKEN_FILE=~/.config/ajq/<client name>.token`)。
作業ディレクトリに `notes.txt` を置いておきます。

### V1. 1件を実行する(レビューなし)
```json
{"idempotency_key": "setup-v1", "agent": "codex", "permission": "workspace_write",
 "workdir": "<allowed_workdirs[0]>", "prompt": "Summarise notes.txt in three lines as report.md.",
 "expected_artifacts": ["report.md"], "auto_review": false, "max_attempts": 2}
```
```bash
ajq job submit -f v1.json && ajq job events <id>
```
確認: `created → claimed → started → completed`、`state=succeeded`、worker 側の `<artifacts_dir>\<id>\final\report.md`。

### V2. レビューまで回す
`agent: claude`、`idempotency_key: setup-v2`、`auto_review` は省略(true)で登録します。
```bash
ajq job list --root <id>
ajq job get <id>
```
確認: codex の review ジョブができて `succeeded` になり、ルートの `review_status` が `approved` か `escalated` になる。

セッションを使う場合はサーバーを先に更新し、続いてワーカーを更新します。専用スコープは不要です。履歴消失の判定設定は[運用手順](../docs/operations.md)を参照してください。

## 任意の MCP 連携

質問票の mcp_gateway が requested=true の場合も、通常のセットアップでは希望と接続先だけを記録します。サーバーマシン上の専用 UID とシステムサービスが必要です。Windows ワーカーや普段のユーザーサービスには追加しません。[運用手順](../docs/operations.md#mcp-ゲートウェイの運用)に沿ってユーザーが上流資格情報を用意し、M7 の隔離と承認境界を確認します。許可リストは空から開始します。接続コードと client_secret の作成・入力、確認済みの写しの公開はユーザーが行います。秘密値を質問票や会話に記録しません。

## 任意のプロジェクト終了通知

`server.idle_escalation` が true ならオーケストレーターを設定し、サーバーの起動引数に `--idle-escalation` を加えます。[運用手順](../docs/operations.md#プロジェクトの終了を上申する)
