# 運用

> AI にセットアップを任せる場合は、[setup/SETUP_PROMPT.md](../setup/SETUP_PROMPT.md) から始めてください。
> このページは、その手順書が参照する詳細です。
>
> このページの systemd と Tailscale の設定は**例**です。実際の適用はリポジトリの持ち主が行います。
> Windows のワーカーの手順は、基本の流れと自動起動まで実機で確認済みです(docs/open-questions.md の C4〜C7)。残りの検証項目も同じページにあります。

## ビルド

```bash
go build -o ajq ./cmd/ajq                                   # このマシン用
GOOS=windows GOARCH=amd64 go build -o ajq.exe ./cmd/ajq      # Windows ワーカー用
```

## トークン

担当(人間、ワーカー、Muse)ごとに別のトークンを発行します。

最初の1つ(画面にログインするためのトークン)は CLI で作ります。2つ目からは、`tokens:write` を持つトークン(持ち主だけ)でログインすれば、画面の「トークン」→「新しいトークンを発行」でも作れます(下の「画面からトークンを発行する」)。

CLI では、トークンは、それを使うマシンの上で作り、ファイルに直接書きます。値は表示されません。

```bash
ajq token new --out ~/.config/ajq/reed.token          # 人用。ajq job は AJQ_TOKEN_FILE で使う
ajq.exe token new --out C:\ajq\win-worker.token       # ワーカー用(そのワーカーのマシンで)
```

表示された `sha256:` の値だけを、サーバーの `tokens.json` に書きます。sha256 は秘密ではないので、マシン間で運んでかまいません。トークンファイルそのものは運びません。
`--out` を付けない `ajq token new` は、トークンの値を画面に表示します(手で配る場合用)。
書式は `examples/tokens.example.json` を参照してください(スコープは [api.md](api.md#スコープ))。
トークンファイルを手で変更したら、サーバーを再起動します。

### トークン設定の移行

新版の起動には `"version": 1` が必要です。旧版からの更新時はサーバーを停止し、設定を安全にバックアップして、コピーで作業します。所有者が reed の場合の例です。

```bash
ajq token migrate --in tokens.old.json --out tokens.v1.json --unlimited reed
```

指定名の既存の `jobs:approve` にだけ `"approve_unlimited": true` を追加します。既存方針は上書きしません。対象がなければフラグを省きます。別の承認者や旧形式の代理承認があるときは、入力コピーで各承認者に [上限または明示的な無制限](api.md) を設定してください。代理承認に無制限を付けないでください。
全件の検証に成功した場合だけ新規ファイルを作ります(0600、既存ファイルは上書き不可)。所有者・権限・配置・ハッシュの対応を確認してから、管理者が設定を差し替え、新版で起動します。古いバイナリでは制限が無視されるおそれがあるため、新設定を旧版で使わないでください。
`ajq token new --out` は秘密とハッシュを作るだけです。手動追加後の検証はサーバー起動時に行い、画面からの追加は保存前にも検証します。

### 画面からトークンを発行する

1. 持ち主のトークンの scopes に `tokens:write` を足し、サーバーを再起動します(この1回だけ)。
2. 画面上部の「トークン」→「新しいトークンを発行」で、名前・表示名・色・権限を選んで「発行」を押します。
3. 値は一度だけ表示されます。「コピー」で写し、使う側(スマホのブラウザ、Muse の設定、ワーカーの `token_file` など)に貼ります。「閉じる」を押すかダイアログを閉じると、二度と表示できません。なくしたら、別の名前で発行し直します。
4. サーバーは sha256 だけを tokens.json に足し、再起動なしで受け付けます。

ワーカー用に発行したときは、値をそのワーカーのマシンのトークンファイルに書きます。Windows なら、「コピー」したあと PowerShell で `Get-Clipboard | Set-Content -Encoding ascii C:\ajq\<名前>.token` を実行します(メモ帳は BOM 付きで保存することがあり、読めなくなるため使いません)。
画面から消したり権限を変えたりはできません。消す・変えるときは、tokens.json を手で直してサーバーを再起動します。

ワーカーのトークンには、`display_name` に人が呼ぶマシンの名前を書きます(例: `win-worker` → `PC`、`ubuntu-worker` → `Server`)。
ブラウザ画面は、担当を「Claude@PC」のように出します。トークン名(ワーカー名)は変えずに済みます。
トークン名は、ジョブの `target_worker` や `lease_owner` に入る名前です。

ワーカーが2台以上(worker スコープのトークンが2つ以上)あるときは、ジョブの `target_worker` が必須です([実行環境を指定する](#実行環境ワーカーを指定する))。
ワーカーが1台なら省けます。

```json
{"name": "win-worker", "display_name": "PC", "sha256": "...", "scopes": ["worker"]}
```

### ワーカーの画面

画面上部のワーカーのバッジを押すと、「ワーカー」の画面が開きます(表示だけ)。

- ワーカーごとに、接続状態、最後の問い合わせ、受け付けている担当、ワーカーが問い合わせのときに報告した `allowed_workdirs`(各マシンの設定ファイルの値)を出します。
- `allowed_workdirs` は、各マシンの設定ファイルを直すと、ワーカーが次の claim 前と実行直前に読み直します。再起動は不要です。実行中のジョブは続行します。設定を読み取れない場合や JSON・許可パスが不正な場合は新規 claim を停止し、取得済みでも実行前なら拒否します。理由はワーカーのログに記録されます。修正後の次の claim でサーバーへの報告も更新されます。他の設定項目は再起動で反映します。

## サーバー(Ubuntu)

### 手動で起動する

```bash
ajq server --db /var/lib/ajq/ajq.db --tokens /etc/ajq/tokens.json --listen 100.x.y.z:8080
```

- `--listen` の既定は `127.0.0.1:8080` です。Tailscale のIP(`tailscale ip -4`)を指定して、**tailnet の内側だけで**待ち受けます。`0.0.0.0` は使いません。
- `--lease` の既定は 2 分です。ワーカーの `heartbeat_seconds` は、その 1/4 程度(30 秒)にします。
- ワークフロー(ルートジョブと、その review・fix)ごとの予算は、既定で有効です。超えるとキューがジョブを止めて `dead`(`budget_exceeded`)にし、上申を作ります([設計](design.md#予算とキルスイッチ))。
  - `--budget-runtime`(既定 60 分):全試行の実行時間の合計。claim の前に判定します。実行中の試行はジョブごとのタイムアウトまで続行できるため、合計が上限を超えることがあります。
  - `--budget-claims`(既定 6) は claim 回数の基準値です。自動レビューの設定が 2 回を超える場合は、追加の 1 回につき 2 claim を上限に足します。`rate_limited`・`session_busy` は数えません。
  - `--budget-same-cause`(既定 2):同じ `error_class` で失敗したワークフローのジョブの数(同じジョブの再試行は 1 つ)。
  - 0 でその上限を外します。長い作業を流すときは、systemd の上書き設定で `ExecStart=` を空にしてから、元のコマンドにフラグを加えた完全な `ExecStart` を書きます([ADR-0020](adr/0020-workflow-budget-and-kill-switch.md))。空のリセットが無いと `ExecStart` が 2 つになり、起動に失敗します。
- DB は WAL モードです。バックアップは `sqlite3 ajq.db ".backup backup.db"` で取ります(`-wal` ファイルを含めた整合が取れます)。
- `--notify-file`(環境変数 `AJQ_NOTIFY_FILE`)は、Discord / Slack の Webhook 通知の設定ファイルです。既定は tokens ファイルと同じディレクトリの `notify.json` です。無ければ通知は止まっています。
  - 設定は画面の「トークン」→「通知」から、持ち主のトークンで行います。サーバーがこのファイルを 0600 で書くので、そのディレクトリにサーバーの書き込み権限が要ります。
  - URL は秘密です。ファイルをコミットしたり、画面・会話・ログに出したりしないでください([ADR-0018](adr/0018-webhook-notifications.md))。

### Codex のネットワーク

- Codex のネットワークは、network か push の印のあるジョブにだけ、ワーカーが開きます([ADR-0019](adr/0019-network-mark.md))。ワーカーの設定の codex の `extra_args` に `sandbox_workspace_write.network_access=true` を入れないでください。入れると、すべての Codex の書き込みジョブがネットワークに出られます。
- `sandbox_workspace_write.writable_roots` に、リポジトリの `.git` を入れる必要はありません。commit の印のジョブは、ワーカーがコミットします。

### オーケストレーター

- tokens.json で、オーケストレーターにする AI のトークンに `"role": "orchestrator"` を足し、サーバーを再起動します。`jobs:read` が要ります。mcp のトークンには付けられません。
- オーケストレーターは `ajq escalation list --state open --forwarded false` で上申を読み、新しいジョブを積んでから `ajq escalation resolve ID --action close`、ユーザーの判断が要るものは `--action forward` にします([ADR-0015](adr/0015-orchestrator-and-escalations.md))。
- 役割を与えても、承認の権限は増えません。承認させるには、別に `jobs:approve` が要ります。push の印のあるジョブは、持ち主しか承認できません。

### プロジェクトの終了を上申する

`ajq server --idle-escalation` で有効にします(既定は無効)。オーケストレーターのトークンがあるときに 30 秒ごとに判定します。移行 0016 より前に終了したジョブだけのプロジェクトには、初回の上申を作りません。移行時に実行中のジョブや、移行後に機能を無効にしている間に終了したジョブは対象です。すでに上申がある場合は前回の終了イベントを基準にします。`--idle-after` は最後の終了からの待ち時間(既定 3m)、`--idle-max-rounds` は人の介入なしで next を続けられる回数(既定 5)です。上限後の次の上申は転送済みで作り、設定済みの Webhook に通知します。手動の forward でも通知します。解除するにはフラグを外して再起動し、残った上申を閉じます。[応答手順](adr/0021-project-idle-escalation.md)

### キルスイッチ

ジョブが暴走したときに、キュー全体を止めます。オーケストレーターと持ち主(`tokens:write`)が入れられ、解除は持ち主だけです。
ブラウザ UI の上部で状態と、操作履歴がある場合は最後に操作したトークン名と日時を確認できます。操作できるトークンには、状態に応じて「キューを止める」または「キルスイッチを解除する」が表示され、一覧の更新中も操作できます。操作権限がない場合は、必要な権限が表示されます。

```bash
ajq killswitch status  # 状態を確認
ajq killswitch on      # 止める
ajq killswitch off     # 解除
```

- 入れると、実行中のジョブはすべて `cancelled` になり、ワーカーは次の heartbeat で CLI を止めます。以後の claim は何も返しません。
- 入れるたびにキュー全体の `kill_switch` 上申が 1 件作られ、持ち主が Webhook を設定していれば通知が届きます。実行中のジョブがなくても通知され、投入済みの状態で同じ操作を繰り返しても上申は増えません。
- キュー中・承認待ちのジョブはそのまま残り、解除すると実行が再開します。不要なものは解除の前に取り消します。
- 状態は DB に残るので、サーバーを再起動しても入ったままです。
- commit の印のあるジョブでワーカーがリース喪失を検知したら、作業ツリーとインデックスの変更を残し、`<data_dir>/quarantine/` に確認用の印を書きます。印があるワーカーは、キルスイッチを解除しても新しいジョブを claim しません。
- `reason` が `interrupted_commit` の印には、ジョブ ID、試行番号、作業ディレクトリが入ります。作業ディレクトリで `git status`、`git diff`、`git diff --cached` を確認し、元からの変更と途中の変更を整理してから印を削除します。同じ作業ツリーを別のワーカーも使う場合は、そのワーカーで作業を再開する前にも確認します。

### systemd

サーバーとワーカーは普段使いのユーザーの systemd ユーザーサービスとして動かします。sudo も専用ユーザーも要りません([ADR-0005](adr/0005-worker-runs-as-everyday-user.md))。
サーバーとワーカーのユニット例は `deploy/systemd/` にあります(既定のパスは `~/.local/bin/ajq`、`~/.local/share/ajq/ajq.db`、`~/.config/ajq/tokens.json`)。

```bash
install -D -m 0755 ajq ~/.local/bin/ajq
install -D -m 0600 tokens.json ~/.config/ajq/tokens.json
mkdir -p ~/.local/share/ajq ~/.config/systemd/user
cp deploy/systemd/ajq-server.service deploy/systemd/ajq-reap.service deploy/systemd/ajq-reap.timer ~/.config/systemd/user/
systemctl --user edit ajq-server   # [Service] Environment=AJQ_LISTEN=<Tailscale の IP>:8080
systemctl --user daemon-reload
systemctl --user enable --now ajq-server ajq-reap.timer
sudo loginctl enable-linger "$USER"   # ログアウト中や再起動後も動かすため(1回だけ。Linger=yes なら不要)
```

- 状態とログ: `systemctl --user status ajq-server`、`journalctl --user -u ajq-server`。
- **版を上げる前に DB をバックアップします。** 新しい版は、起動時に DB のマイグレーションを自動で行います(`PRAGMA user_version` で管理。適用済みのものは飛ばします)。
  実行中のジョブが無いことを確かめてから、サーバーが動いたままでも取れる SQLite のオンラインバックアップを使います。

  ```bash
  ajq job list --state running                # 空であることを確かめる
  db=~/.local/share/ajq/ajq.db                # サーバーの --db(AJQ_DB)
  python3 -c "import sqlite3,sys,time; s=sqlite3.connect(sys.argv[1]); d=sqlite3.connect(sys.argv[1]+'.bak-'+time.strftime('%Y%m%d-%H%M')); s.backup(d)" "$db"
  # sqlite3 コマンドがあれば: sqlite3 "$db" ".backup $db.bak-$(date +%Y%m%d-%H%M)"
  ```

  戻すときは、サーバーを止めてバックアップを `ajq.db` に置き換え、`ajq.db-wal` と `ajq.db-shm` を消してから、前のバイナリ(`ajq.old`)で起動します。
- チェックアウトから作り直して入れ替えるときは、`scripts/redeploy-server.sh` を使います。バイナリと待ち受けのアドレスはユニット(上書き設定を含む)から読むので、置き場所は書き込まれていません。ユニット名が違うときは `AJQ_SERVER_UNIT` で渡します。手順は次のとおりです。
  1. ユニットの `ExecStart` にあるバイナリをビルドし直して置き換えます。前のバイナリは `<バイナリ>.old` に残します。
  2. サービスを再起動し、`/healthz` を確かめます。
  3. 応答が無ければ、前のバイナリに戻して再起動します。

  4. 同じマシンのワーカーを `ajq-worker.service` で動かしていれば、それも再起動して新しいバイナリにします。ジョブを実行中なら、終わるまで待ちます(最大 `AJQ_WORKER_WAIT` 秒、既定 1800。過ぎたら再起動せずに警告を出します)。

  ジョブの状態は SQLite に残るので、実行中のジョブは失われません。ワーカーは、数秒の停止中も再試行を続けます。
- Tailscale のIPがまだ無いうちは待ち受けに失敗します。`Restart=on-failure` で 10 秒ごとに再試行します。
- `ajq-reap.timer` は 1 分ごとに、期限切れリースを回収します(claim の中でも同じ回収を行うので、止まっていても正しさは保たれます。ワーカーが claim に来ないときに `dead` へ移すためと、状態を見えるようにするための処理です)。

## リリース

ビルド済みの `ajq` を GitHub の Releases に置きます(Linux amd64/arm64、Windows amd64、macOS arm64)。

```bash
git tag v0.1.0 && git push origin v0.1.0
scripts/build-release.sh v0.1.0                 # dist/release/v0.1.0/ に作る(SHA256SUMS 付き。版を省くと git describe の値)
gh release create v0.1.0 dist/release/v0.1.0/* --title v0.1.0 --notes "..."
```

- 版は `ajq version` に出ます。
- 更新の順番: サーバー → 各ワーカー。サーバーは動いたまま `scripts/redeploy-server.sh` で入れ替えます(ワーカーは止めなくてかまいません。数秒の停止中は再試行します)。
  同じマシンのワーカー(`ajq-worker.service`)は、このスクリプトが一緒に再起動します。Windows のワーカーは、そのマシンで `scripts/update-worker.ps1`(Git Bash なら `update-worker.sh`)を使います([ワーカー(Windows)](#ワーカーwindows))。
  新しいワーカーを古いサーバーにつなぐと、claim が 400 で拒まれることがあるので、サーバーを先にします。

## Tailscale ACL(任意)

tailnet が自分の端末だけなら、絞らなくてかまいません(tailnet の外からは届かないため)。他の人の端末や共有ノードがあるときは、次のように絞ります。

方針: サーバーの 8080 番に届くのは、ワーカーと管理者の端末だけにします。ワーカー側には何も開けません(pull 型)。

```jsonc
{
  "tagOwners": {
    "tag:ajq-server": ["autogroup:admin"],
    "tag:ajq-worker": ["autogroup:admin"]
  },
  "grants": [
    // ワーカー → API
    {"src": ["tag:ajq-worker"], "dst": ["tag:ajq-server"], "ip": ["tcp:8080"]},
    // 管理者の端末 → API(承認、取り消し、照会)
    {"src": ["autogroup:admin"], "dst": ["tag:ajq-server"], "ip": ["tcp:8080"]}
  ]
}
```

- Ubuntu に `tag:ajq-server`、Windows PC に `tag:ajq-worker` を付けます。
- 既存のポリシーに「全員から全員へ」のような広いルールがあると、上のルールで絞れません。そのルールの対象から `tag:ajq-server` の 8080 番を外してください。
- tag:ajq-worker から他の宛先への通信は、このルールでは許可していません(ワーカーが必要とするのはサーバーへの送信だけです)。
- Tailscale Funnel でインターネットに公開しないでください(このフェーズの条件)。tailnet の内側だけの Serve(画面の HTTPS 化)は例外です([ブラウザ UI を HTTPS で開く](#ブラウザ-ui-を-https-で開く任意))。
- 追加の防御として、Ubuntu のファイアウォールで `tailscale0` 以外からの 8080 番を拒否してもかまいません(例: `ufw allow in on tailscale0 to any port 8080`)。

## ワーカー(Windows)

1. ワーカーは普段使いのユーザーで動かします(専用ユーザーは作りません。[ADR-0005](adr/0005-worker-runs-as-everyday-user.md))。そのユーザーで Claude Code CLI と Codex CLI にログインしておきます。
2. `C:\ajq\` に `ajq.exe`、`worker.json`(`examples/worker.example.json` が元)、`worker.token` を置きます。`worker.token` は、そのユーザーだけが読めるようにします。
3. `allowed_workdirs` に、エージェントに触らせてよい作業ディレクトリだけを書きます。
4. そのユーザーのスタートアップフォルダーにショートカットを置き、サインイン時に起動します(管理者権限は不要。2026-12-21 に確認):

```powershell
$lnk = (New-Object -ComObject WScript.Shell).CreateShortcut((Join-Path ([Environment]::GetFolderPath('Startup')) 'ajq-worker.lnk'))
$lnk.TargetPath = "$env:SystemRoot\System32\WindowsPowerShell\v1.0\powershell.exe"
$lnk.Arguments = '-NoProfile -WindowStyle Hidden -Command "Start-Process -FilePath ''C:\ajq\ajq.exe'' -ArgumentList ''worker'',''--config'',''C:\ajq\worker.json'' -WorkingDirectory ''C:\ajq'' -WindowStyle Hidden -RedirectStandardError (''C:\ajq\data\worker-'' + (Get-Date -Format ''yyyyMMdd-HHmmss'') + ''.log'') -RedirectStandardOutput ''C:\ajq\data\worker-stdout.log''"'
$lnk.WorkingDirectory = 'C:\ajq'
$lnk.WindowStyle = 7   # 起動用の PowerShell を最小化で開く(すぐ終わる)
$lnk.Save()
```

- タスクスケジューラーの `schtasks /Create /SC ONLOGON` は、管理者でない PowerShell では `Access is denied` になります。
- 起動はサインインから 1〜2 分遅れます。ワーカーのウィンドウは出ず、ログは `C:\ajq\data\worker-<起動日時>.log` に出ます(起動のたびに新しいファイルができます)。止めるときは `Stop-Process -Name ajq` を使います。
- **更新:** `scripts/update-worker.ps1` を使います(Git Bash からは `scripts/update-worker.sh`。中で `.ps1` を呼ぶので手順は同じで、2つは同じフォルダーに置きます)。
  置き場所はスクリプトに書き込まれていません。インストール先を `-Dir`(`--dir`)か環境変数 `AJQ_DIR` で渡します。自分の値は、リポジトリの外(自分用のラッパーやユーザー環境変数)に置きます。

  ```powershell
  powershell -ExecutionPolicy Bypass -File update-worker.ps1 -Dir <インストール先>
  ```

  ```bash
  sh update-worker.sh --dir /c/<インストール先>                      # Git Bash のパスはそのまま渡せる
  AJQ_DIR=/c/<インストール先> sh update-worker.sh --new-exe ~/Downloads/ajq.exe
  ```

  新しい版の渡し方は次のどれかです。
  - **このマシンのチェックアウトからビルドして、そのまま更新する**(Go が要ります): `-Build` / `--build`。

    ```bash
    git pull && AJQ_DIR=/c/<インストール先> ./scripts/update-worker.sh --build
    ```

  - `scripts/build-release.sh <版>` の出力を使う: `-Release <版>` / `--release <版>`(`dist/release/<版>/` の Windows 用を使います)。
  - ファイルを指定する: `-NewExe` / `--new-exe`。何も指定しなければ `<インストール先>\ajq-new.exe` を使います。
  設定ファイルとログの場所が既定(`<インストール先>\worker.json`、`<インストール先>\data`)と違うときは、`-Config` / `-LogDir`(`AJQ_WORKER_CONFIG` / `AJQ_WORKER_LOG_DIR`)で渡します。

  1. 新しいバイナリが動くか(`version`)を確かめます。
  2. そのインストール先の `ajq.exe` で動いているワーカーが、ジョブを実行中(claude などの子プロセスがある)なら、終わるまで待ちます(最大 `-WaitSeconds`、既定 1800 秒。過ぎたら何も変えずに止まります。`-Force` で中断して進めます)。
  3. ワーカーを止め、`ajq.exe` を `ajq.exe.old` に残して置き換え、見えないウィンドウで起動します(ログは起動のたびに新しいファイル)。
  4. 起動しなければ、`ajq.exe.old` に戻して起動し直します。

  `ajq.exe` をマシンに運ぶ作業は別です(Releases から取る、`scripts/build-release.sh` や `GOOS=windows go build` の結果をコピーする、など)。
- `ajq.exe worker` をコンソールで直接動かしている場合、ウィンドウの中をクリックすると選択モードになり、ログを書く時点でワーカーが止まります。Esc で解除します。

- `claude` が `.cmd` のシム(npm で入れた場合)だと、引数の扱いで問題が起きることがあります。ネイティブの `claude.exe` を `command` に絶対パスで指定することを勧めます([open-questions.md](open-questions.md) を参照)。
- ジョブごとのログは `data_dir\logs\<job_id>\attempt-<n>\`、送信待ちは `data_dir\outbox\` にあります。

## ワーカー(Linux。例: サーバーマシン)

サーバーと同じマシンでもワーカーを動かせます。`examples/worker.linux.example.json` が元です。

- `agents` に `claude` を加えると、claude のジョブも受けます。
- 実行先は、ジョブの `target_worker` で決まります(ワーカーが2台以上なら必須。[実行環境を指定する](#実行環境ワーカーを指定する))。
- 加えて、ワーカーは claim のときに `allowed_workdirs` をサーバーに送り、サーバーはその中に `workdir` があるジョブだけを渡します。実行先の決まっていない古いジョブが、フォルダーの無いマシンで失敗するのを防ぎます。
  古いワーカーは `allowed_workdirs` を送らないので、この絞り込みが効きません。サーバー → 各ワーカーの順に更新します(古いサーバーは新しいワーカーの claim を 400 で拒みます)。
- `allowed_workdirs` には、そのマシンの作業ディレクトリだけを書きます。
- `server_url` は、サーバーの `--listen` のアドレスにします。Tailscale のアドレスだけで待ち受けているときは、同じマシンでも `127.0.0.1` ではつながりません。
- `claude.command` と `codex.command` は絶対パスで書きます(`which claude`)。systemd や cron から起動すると、`PATH` に `~/.local/bin` が入らないことがあるためです。
- トークンの `display_name` を `Server` にしておくと、画面で「Claude@Server」と出ます。
- 常駐させるときは、systemd のユーザーサービスにします(ログイン中でなくても、再起動後も動きます)。

  ```bash
  cp deploy/systemd/ajq-worker.service ~/.config/systemd/user/
  systemctl --user edit ajq-worker   # バイナリと設定が既定(~/.local/bin/ajq、~/.config/ajq/worker.json)と違うときだけ:
                                   # [Service] ExecStart= と ExecStart=<バイナリ> worker --config <設定ファイル>
  systemctl --user enable --now ajq-worker
  ```

  状態とログ: `systemctl --user status ajq-worker`、`journalctl --user -u ajq-worker`。
  サーバーと同じバイナリを使うなら、`scripts/redeploy-server.sh` がワーカーも再起動します(ユニット名が違うときは `AJQ_WORKER_UNIT` で渡します)。
- 試しに手で動かすだけなら: `ajq worker --config <設定ファイル>`。

## 実行環境(ワーカー)を指定する

- ジョブの `target_worker` に、ワーカーのトークン名を書きます(CLI では `--target-worker`、画面では新規ジョブの「実行環境」)。指定したワーカーだけが claim します。
- ワーカーが2台以上なら必須です。省くと 400 になり、メッセージに候補が出ます。画面では「選んでください」から選びます。
- ワーカーが1台なら省けます。サーバーがそのワーカーを入れます(画面でも自動で選ばれます)。
- 再開(resume)のジョブは、省くと、そのセッションを前に実行したワーカーになります。セッションはそのマシンにしか無いためです。
- そのフォルダーを実行してよいかは、各ワーカーの `allowed_workdirs` が決めます。外のフォルダーを指すジョブは、そのワーカーが claim しないので待ち続けます。
- 存在しないワーカー名は、登録時に 400 になります。
- 画面上部のバーに、ワーカーごとの接続状態と受け付けている担当が出ます(例: 「● PC claude・codex」「○ Server 未接続」)。接続中とは、2 分以内に問い合わせかハートビートがあったことです。
- 新規ジョブの画面と、承認待ち・実行待ちのジョブの詳細には、今つながっているワーカーで実行できるかどうかが出ます。指定先が未接続のときや、指定先がその担当を受け付けていないときは、⚠ で知らせます。登録や承認は止めません。
- レビューと修正のジョブは、ルートと同じワーカーで実行されます。
- 画面の表示は「担当@環境」です。実行済み・実行中なら実際に実行したワーカー、未実行なら指定先、指定が無い古いジョブなら「—」です。ツールバーの「すべての環境」で絞り込めます。承認の確認ダイアログにも実行環境が出ます。

## よく使う操作

```bash
export AJQ_URL=http://100.x.y.z:8080 AJQ_TOKEN_FILE=~/.config/ajq/reed.token
ajq job submit -f job.json                 # 登録
ajq job submit -f job.json --require-approval
ajq job submit -f job.json --target-worker ubuntu-worker   # サーバーマシンだけで実行させる
ajq job list --state awaiting_approval
ajq job approve <id>
ajq job get <id>
ajq job events <id>
ajq job list --root <produce のジョブID>     # レビューと修正の子ジョブ
ajq job cancel <id>
```

## ブラウザで確認する

サーバーの `http://<--listen のアドレス>/ui/` を開き、`jobs:read` を持つトークン(人用のトークンファイルの中身)を入力します。

- 一覧の各行には、何をするジョブかの見出し(ジョブの `title`、無ければプロンプトの先頭から作ったもの)と、状態・担当・権限・作業ディレクトリ・依頼主が出ます。レビューと修正のジョブは、元のジョブのすぐ下に字下げして並びます。
- 表示できるもの: ジョブ一覧(状態のチップで絞り込み、検索、60 秒ごとの自動更新)、ジョブ詳細(回答、成果物、プロンプト、結果、エラー)とイベント、ワークフロー単位の表示、エージェントの一時停止状態。通常の一覧はレビュー以外の最新 10 件と、それらをレビュー対象とするレビュージョブを表示します。「さらに古い10件を表示」で 10 件ずつ表示範囲を最大 1000 件まで広げられ、自動更新でもその範囲を維持します。状態・ワーカー・検索・ワークフローの絞り込み時は従来の最大 200 件を取得します。
- 回答・プロンプトの「全文を開く」と「結果のJSONを見る」で、開いた時点の内容を別のダイアログで閲覧できる。自動更新中も閲覧位置と選択を維持する。ダイアログ内でコピーできる。最新の内容は閉じて開き直す。
- 一覧の取得中にキューを停止・解除した場合は、進行中の更新が終わり次第、一覧を再取得します。
- 画面上部の「トークン」から登録済みトークンの名前、表示名、権限、色、ワーカーかどうかを確認できます。持ち主は各カードの「表示名を変更」から保存できます。空欄で元の内部識別子の表示に戻ります。内部識別子の name はジョブや認証で使用するので変更しないでください。値と sha256 は表示しません。`tokens:write` があれば、同じ画面で新しいトークンを発行できます([画面からトークンを発行する](#画面からトークンを発行する))。
- 承認待ちの件数は、「承認待ち N」のチップとタブのタイトル(`(N) ajq キュー`)に出ます。チップを押すと、承認待ちだけを表示します。
- 各ジョブに「誰から誰へ」のバッジが出ます(例: 「Ⓜ muse → Co Codex [PC]」)。
  - 左は依頼主です。丸いアイコンです。レビューと修正のジョブは「⚙ 自動」です。
  - 右は担当と環境です。担当は角丸のアイコンで、既定では Claude は橙、Codex は緑です。
  - 環境(ワーカー)は、表示名を枠で囲んだ横長のバッジです。画面上部の接続状態にも同じ色で出ます。
  - 実行先が未定のジョブは、環境が「未定」と点線で出ます([実行環境を指定する](#実行環境ワーカーを指定する))。
  - 色は、指定が無ければ名前(ワーカーはトークン名)から自動で決まり、毎回同じ色です。
  - 色を指定するには、tokens.json の一番上に `colors` を書き、サーバーを再起動します。キーは依頼主やワーカーのトークン名、または担当の名前(`claude`、`codex`)、値は `#rrggbb` です。書かなかった名前は自動のままです。
    ```json
    {"version": 1, "tokens": [...], "colors": {"reed": "#3f6fd8", "muse": "#8e44ad", "win-worker": "#0369a1", "codex": "#178a73"}}
    ```
    文字は白なので、濃い色にします。形式が違うと、サーバーは起動しません。
- スマホでも使えます。一覧のジョブをタップすると、詳細が全画面で開きます。戻る操作か「✕」で閉じます。承認待ちの行の「承認」ボタンは、行の中から押せます。
- キー操作: `j`/`k`(または `↓`/`↑`)で選択を移動、`Esc` で詳細を閉じる、`/` で検索、`r` で更新、`n` で新規ジョブ、`a` で承認(確認あり)、`?` で説明を表示。
- トークンに `jobs:approve` があれば `awaiting_approval` のジョブの行と詳細欄に「承認」、`jobs:cancel` があれば終わっていないジョブに「取り消し」のボタンが出ます。どちらも確認ダイアログの後に実行します。CLI の `ajq job approve` / `ajq job cancel` と同じ操作です。
- 承認すると、エージェントが実際に動き出します。承認する前に、詳細欄でプロンプト・permission・mode を確かめます。
- トークンに `jobs:create` か `jobs:propose` があれば、「新規ジョブ」でジョブを登録できます。「承認待ちで登録する」が既定でオンです(`jobs:propose` だけのトークンは常に承認待ち)。詳細欄の「複製して新規」は設定とプロンプトを写し、「続きを依頼」は同じセッションを再開します(セッションは作ったマシンにしか無いので、別のマシンのワーカーが受け取ると失敗します)。
- トークンは、既定ではそのタブの `sessionStorage` にだけ保存され、タブを閉じると消えます。ログイン時に「このブラウザに記憶する」を選ぶと `localStorage` に保存され、次からは入力不要です。共用の PC では選ばないでください。「トークンを消す」で両方から消えます。Cookie は使いません。
- 画面はサーバーと同じアドレスで待ち受けるので、tailnet の内側からだけ開けます。HTTP のままなので、tailnet の外に公開しません。スマホなどで PWA としてインストールしたいときは、次の節で HTTPS にします。

### ブラウザ UI を HTTPS で開く(任意)

画面を Tailscale 越しに使うなら、HTTPS を推奨します。必須ではありません。

**なぜ HTTPS か**
- ブラウザは、PWA のインストールなどの機能を secure context(HTTPS か `localhost`)にだけ許します。
- Tailscale は通信を WireGuard で暗号化しますが、ブラウザが見るのは URL のスキームです。`http://100.x.y.z:8080/ui/` のような origin は、暗号化されていても HTTPS とは扱われません。
- 例: Android の Chrome では、HTTPS にしたあとで PWA としてインストールできた、というユーザーの実測があります。ブラウザや端末の版によって結果は変わるので、一般的な保証ではありません。

**変わらないこと**
- 公開範囲は tailnet の内側のままです。Funnel(インターネット公開)は使いません。
- Tailscale のアクセス制御([Tailscale ACL](#tailscale-acl任意))と、AJQ のトークン認証は、そのまま使います。AJQ 側の認証の変更は要りません。ACL で 8080 番だけを許可している場合は、画面を開く端末(管理者)に限って、サーバーの 443 番(`tcp:443`)も許可します。
- 既存の HTTP の待ち受け(`--listen`)は止めません。CLI(`AJQ_URL`)とワーカー(`server_url`)は、今までの HTTP のアドレスにつないだままで動きます。HTTPS は画面用の追加の入口です。
- Tailscale を使わない構成(`127.0.0.1` だけ)は対象外で、そのまま使えます。

**事前の準備(tailnet で一度だけ)**
1. Tailscale の管理画面(DNS のページ)で、MagicDNS を有効にし、「HTTPS Certificates」を有効にします。
2. 証明書は無料で、tailnet 専用の `*.ts.net` のドメイン(例: `<machine>.<tailnet-name>.ts.net`)で発行されます。独自のドメインは要りません。
3. **注意**: 発行された証明書は証明書透明性(Certificate Transparency)のログに公開されます。ホスト名(マシン名と tailnet 名)が、外から見える形で残る場合があります。公開したくない名前は、マシン名を変えてから有効にします。

**手順**

Serve は、同じマシンのループバック(`127.0.0.1`)のポートにプロキシします。AJQ が Tailscale の IP だけで待ち受けている構成(上の `--listen 100.x.y.z:8080`)では、`127.0.0.1` に誰も待ち受けていないので、そのままでは中継できません。AJQ の待ち受けは変えずに、ループバック専用の中継を足します(SQLite を共有する 2 つ目の `ajq server` は起動しないでください)。

1. ループバック専用の中継を起動します(例は `socat`。ほかに `systemd-socket-proxyd` でもかまいません)。Tailscale の IP へ転送するだけで、AJQ には手を入れません。
   - 一時的な検証用(フォアグラウンド。端末を閉じるか `Ctrl+C` で止まり、再起動後は戻りません):
     ```bash
     socat TCP-LISTEN:18080,bind=127.0.0.1,fork,reuseaddr TCP:100.x.y.z:8080
     ```
   - 常駐させる場合(Serve の `--bg` は常駐するので、中継も常駐させます)。`~/.config/systemd/user/ajq-relay.service` の例です(`socat` のパスは `command -v socat` で確かめます)。
     ```ini
     [Unit]
     Description=Loopback relay for Tailscale Serve to ajq-server
     After=ajq-server.service

     [Service]
     ExecStart=/usr/bin/socat TCP-LISTEN:18080,bind=127.0.0.1,fork,reuseaddr TCP:100.x.y.z:8080
     Restart=on-failure
     RestartSec=10

     [Install]
     WantedBy=default.target
     ```
     ```bash
     systemctl --user daemon-reload
     systemctl --user enable --now ajq-relay   # 起動して、ログイン時にも起動する
     systemctl --user status ajq-relay
     systemctl --user disable --now ajq-relay  # 停止して、自動起動も外す
     ```
   AJQ が `127.0.0.1:8080` で待ち受けている構成なら、中継は要りません。次の手順の宛先を `http://127.0.0.1:8080` にします。
2. Serve で HTTPS にします(サーバーのマシンで)。
   ```bash
   tailscale serve --bg --https=443 http://127.0.0.1:18080
   tailscale serve status
   ```
   `status` に、`https://<machine>.<tailnet-name>.ts.net` が tailnet 内向け(Funnel ではない)として出ることを確かめます。
3. 別の端末のブラウザで `https://<machine>.<tailnet-name>.ts.net/ui/` を開きます。

**検証**
- 次の `curl` が成功する。`<machine>.<tailnet-name>.ts.net` は `tailscale serve status` に出た実際のホスト名に置き換えます。`<` `>` のままだとシェルがリダイレクトと解釈するので、URL は必ず引用符で囲みます。
  ```bash
  curl -sS "https://<machine>.<tailnet-name>.ts.net/healthz"
  ```
- 従来の `http://100.x.y.z:8080/ui/` と CLI(`ajq job list`)、ワーカーの claim が、変わらず動く。
- 画面でトークンを入力して一覧が出る。スマホでは、ブラウザのメニューに「アプリをインストール」などが出る。
- tailnet の外(Tailscale を切った端末)から開けない。

**注意**
- origin が変わります。`http://100.x.y.z:8080` と `https://<machine>.<tailnet-name>.ts.net` は別の origin なので、旧 HTTP の画面で保存した認証情報(`sessionStorage` / `localStorage` のトークン)や言語の選択は引き継がれません。HTTPS の画面で、トークンを入れ直します。トークンは作り直しません。
- 中継(と Serve)を通るので、AJQ から見た接続元は、元のクライアントの IP ではなくなります(中継のマシン自身のアドレスになります)。接続元の IP に頼ったログの確認や制限は、HTTPS の入口では使えません。

**ロールバック**
```bash
tailscale serve --https=443 off   # この Serve の設定だけを外す
# 他の Serve の設定も全部消すなら: tailscale serve reset
```
中継も止めます。
- systemd で常駐させた場合: `systemctl --user disable --now ajq-relay` のあと、ユニットのファイルを消して `systemctl --user daemon-reload` を実行します。
- フォアグラウンドで起動した場合: そのターミナルで `Ctrl+C` を押します。ターミナルが無いときは `pkill -f 'socat TCP-LISTEN:18080'` で止めます。

AJQ 本体と HTTP の待ち受けには手を入れていないので、元の HTTP の使い方にそのまま戻ります。

参考(公式):
- [Tailscale Serve](https://tailscale.com/docs/features/tailscale-serve)
- [`tailscale serve` コマンド](https://tailscale.com/docs/reference/tailscale-cli/serve)
- [HTTPS 証明書の設定](https://tailscale.com/docs/how-to/set-up-https-certificates)

<!-- UNVERIFIED: tailscale serve の書式とプロキシ先の制約、証明書の有効化手順は公式ページで確かめていない(docs/open-questions.md の U14)。 -->

## モデル対応表の導入

1. 更新前に上記のオンラインバックアップ手順で実際の `--db` を保存する。WAL 使用中の DB 本体だけをコピーしない。
   バックアップに `sqlite3 <バックアップのパス> 'PRAGMA integrity_check;'` を実行して `ok` を確認する。
2. サーバーと全ワーカーを更新する。起動時の移行 0004 は既存行に NULL 許容の列を追加し、空の対応表を作る。
   旧ワーカーは指定を反映できない。ワーカーの extra_args に固定のモデル指定があれば競合を避けるため外す。
3. 管理者だけに tokens.json の scopes で `jobs:read` と `models:write` を付与し、変更時にサーバーを再起動する。
   GUI のワーカー画面で「モデル対応表」を開き、各 CLI で利用可能な名前を入力して保存する。閲覧だけなら `jobs:read` でよい。
   空欄は CLI 既定。保存は表全体を置換する。再開時も最新の表を使うので、同じモデルが必要なら詳細設定で直接指定する。
4. ワーカーごとに変えたいときは、同じ画面の「対象」でワーカーを選んで保存する(`PUT /workers/{name}/tiers`)。
   ワーカーの表の空欄は全体の表、それも空欄なら CLI 既定を使う(入力欄の薄い文字が、そのとき使われる値)。
   「全体の表に戻す」でワーカーの表を消す。入力候補はワーカーが起動時に報告したモデル一覧で、一覧に無い名前は注記が出るだけで保存も実行もできる。
   一覧はワーカーを再起動すると取り直す。

## 同時実行数

ワーカー1つが同時に動かすジョブ数は、worker.json の2つの値で決まります。数えるのはジョブの `permission` だけです(`kind` が produce / review / fix のどれでも同じ。review は `read_only`、fix は元のジョブと同じ permission)。

| 項目 | 対象 | 既定 |
| --- | --- | --- |
| `concurrency` | `workspace_write` のジョブ | 1 |
| `read_only_concurrency` | `read_only` のジョブ(`concurrency` とは別枠) | 8 |

- 既定では、書き込むジョブは1つずつ、読むだけのジョブはその横で最大 8 個まで同時に動きます。書き込むジョブが待っていても、読むだけのジョブは待たされません。逆も同じです。
- `read_only_concurrency` は暴走を防ぐための上限です。0 や省略は既定の 8 になります。CLI のプロセス数や API の利用上限に合わせて増減してください。
- 変えたあとはワーカーの再起動が必要です(実行中のジョブが無いときに行う)。
- 同じセッションレーンのジョブは、permission に関係なく登録順に1つずつ動きます。同じセッションを使うジョブも同時には動きません。
- 同じ `workdir` を書き込むジョブ同士の競合は、`concurrency` が 1 なら起きません(2 以上にすると、今までどおり同じ workdir に同時に書き込むことがあります)。読むだけのジョブは、書き込み中のジョブと同じ workdir を読むことがあり、書きかけのファイルを見る可能性があります。これは仕様として許容しています。書き終わった状態を読ませたいときは、セッションレーンに入れるか、書き込みジョブの完了後に登録してください。
- ワーカーは片方の枠が埋まると、もう片方の permission だけを `POST /jobs/claim` の `permissions` で求めます。この項目を知らない古いサーバーは 400 を返すので、サーバーを先に更新します(両方の枠が空いているときは送らないので、そのあいだは古いサーバーでも動きます)。

## 保護するファイル(H-1)

`workspace_write` のジョブは作業ディレクトリの中ならどこにでも書けます。その中には、後で**サンドボックスの外で**読み込まれて動くファイルがあります(Claude の `hooks`、プロジェクトの MCP サーバー、git のフックなど)。CLI にこれらへの書き込みを確実に拒否させる方法が無いため、ワーカーは `workspace_write` のジョブの実行前後で次のファイルのハッシュ(と権限ビット、シンボリックリンクの行き先)を比べます。対象は作業ディレクトリと、`allowed_workdirs` の根までの親ディレクトリです(サブディレクトリは見ません)。実装は `internal/worker/protect.go`。

| 段階 | 対象 | 変わっていたとき |
| --- | --- | --- |
| block(人の操作なしで実行される) | `.claude/settings.json`、`.claude/settings.local.json`、`.claude/hooks/`、`.mcp.json`、`.codex/config.toml`、`.gemini/settings.json`、`.vscode/settings.json`、`.vscode/tasks.json`、`.git/hooks/`、`.git/config`、`.git`(ファイルのとき) | ジョブを `protected_path_modified` で失敗させ、再試行せずに `dead` にする。ワーカーは `<data_dir>/quarantine/` に印を書き、**印がある間はジョブを claim しない**(read_only も) |
| fail(エージェントの規則。ジョブに書き換えさせない) | 作業ディレクトリと親の `AGENTS.md`、`CLAUDE.md` | ジョブを `protected_path_modified` で失敗させ、再試行せずに `dead` にし、上申を作る。サンドボックスの外で実行されるものではないので、ワーカーは claim を続ける |
| warn(以後のプロンプトを左右する、または人や CI が実行する) | `CLAUDE.local.md`、`.claude/CLAUDE.md`、`.claude/commands/`、`.claude/agents/`、`.claude/skills/`、`GEMINI.md`、`.agents/`、`.envrc`、`.github/workflows/`、`.husky/`、`.githooks/`、`.pre-commit-config.yaml`、`Makefile`、`package.json` | ジョブは失敗させない。結果の `protected_changes` に `{"path","change","level"}` の一覧が入る |

止まったときの手順:

1. ジョブの `error_message` か、印のファイル(`<data_dir>/quarantine/*.json`)で、変わったファイルを確かめる。
2. 中身を確かめ、意図しないものなら元に戻す(`git diff` / `git checkout -- <path>`。`.git/hooks` と `.git/config` は git の管理外なので手で確かめる)。**確かめ終わるまで、その作業ディレクトリで Claude などの CLI を開かない**(フックが動きます)。
3. 印のファイルを消す。ワーカーは次の poll から claim を再開します(再起動は不要)。

fail(`AGENTS.md`、`CLAUDE.md`)で止まったときは印は書かれません。`error_message` に出たファイルを確かめて、意図しない変更なら元に戻します。規則を変えたいときは、人が直接編集します。

意図して設定を変えたいとき(権限を足すなど)は、ジョブにさせずに人が直接編集してください。warn のファイルの変更も、レビューやマージの前に `protected_changes` を見て確かめてください。

限界: 検知であって防止ではありません。ファイルは止まった時点で書かれたままです。ワーカーの外(人の CLI、エディター)からは、確かめる前に読み込まれることがあります。`concurrency` を 2 以上にすると、同じ作業ディレクトリで並行して動いた別のジョブの変更が、どちらのジョブにも記録されることがあります。

## セッション管理の運用

更新順はサーバー、ワーカー、依頼主。旧ワーカーは通常ジョブだけを処理する。閲覧には jobs:read、切り替え・解除・憲章編集・閉鎖には jobs:create を使う。jobs:propose だけのトークンはレーンを変更できない(承認なしの引き継ぎジョブを生むため)。他人が作ったレーンを変更できるのは持ち主(tokens:write または上限なしの jobs:approve)だけ。専用スコープは不要で、提案ジョブは引き続き承認を待つ。
worker.json の claude / codex 内の session_not_found_patterns は履歴消失を判定する正規表現の配列。省略時は[設計書 §8.1](session-management-design.md)の既定値、空配列で無効になる。

```sh
ajq session list --project video-x
ajq session get video-x/claude/editor
ajq session events video-x/claude/editor
ajq session rotate video-x/claude/editor --reason '編集方針を変更'
ajq session unblock video-x/claude/editor --action retry --reason '履歴を復旧'
```

各コマンドは状態に合わせて選ぶ。移設する場合は事前に待機中のジョブと新しい実行先の allowed_workdirs を確認する。既に登録したジョブの実行先は自動変更されない。移設後に不一致のジョブがあれば取り消し、理由付きで解除して再登録する。

## MCP ゲートウェイの運用

### サーバーマシンでの隔離と起動

R18 の対象はゲートウェイだけです。ユーザーがサーバーマシンにログイン不可の専用システムユーザーと同名グループ `ajq-mcp` を用意します。兼用・追加グループ・sudo 権限は禁止です。[システムユニット例](../deploy/systemd/ajq-mcp.service)を /etc/systemd/system に置き、管理者所有で書き換え不可の専用バイナリを ExecStart の場所に置きます。ユーザーサービスには登録しません。

- [設定例](../examples/gateway.json)を /etc/ajq-mcp/mcp.json に置きます(root:ajq-mcp、0640)。listen は loopback IP とポートを明記し、ajq_url は内部サーバーの実アドレス、public_url は HTTPS の発行元に合わせます。作業場所はワーカー側の絶対パスです。サーバーマシンにマウントしません。
- ユーザーが参加者ごとに `ajq token new --out <新規ファイル>` で上流用を用意します。専用 UID 所有の通常ファイル 0600 で配置し、サーバー側にハッシュ、名前 mcp-chatgpt、profile=mcp、jobs:propose と jobs:read のみ、例では max_pending=2 を設定します。起動時と10分ごとに whoami の応答(200)と sessions、events、tokens の GET がそれぞれ 403 になることを検査します。起動時の不一致は起動失敗、稼働中は上流操作を停止します。
- 書き込み先は専用の /var/lib/ajq-mcp (0700)です。既存のサーバー DB、tokens.json、承認用ファイル、SSH 鍵、制御ソケットの実パスを確認し、例の InaccessiblePaths を補います。通信先もホスト側で上流に制限します。ユーザーがシステム側で daemon-reload 後に ajq-mcp.service を起動し、停止時は同サービスだけを止めます。設定変更後は再起動します。
- M7 でユーザー同席のもと、サービス内からダミーの保護対象への読み書きと制御ソケットへの接続が拒否されること、tailnet 内での一巡と段階0の承認拒否を確認します。確認前は外部公開しません。入口は[設計 §8](mcp-gateway-design.md)の MCP・OAuth・メタデータ経路だけを転送し、ajq server と UI は非公開です。入口でもヘッダー・クエリ・本文を記録せず、転送元 IP の上書きが保証されるまで trust_forwarded_for は false とします(open-questions U-M8)。false のあいだは外部の全員が `127.0.0.1` に見えるため、未認証の経路(メタデータ・DCR・認可画面・token)は外部の誰かの連打で全体の上限に達し、一時的に 429 になることがあります。接続済みの参加者の `/mcp` は別枠なので止まりません。認可画面で 429 が続くときは時間を置いて再試行します。接続コードを5回間違えるとそのコードは無効になるので、下の手順で再発行します。

### ユーザーが行う登録と失効

以下は管理権限を持つユーザーが自分のシェルから実行する例です。各コマンドに `sudo -u ajq-mcp --` を付けて実行先の UID を指定します。専用ユーザーのログインや専用ユーザー自身の sudo 権限は不要です。AI や Muse には作成を依頼しません。設定例の許可リストは空です。契約・管理画面・通信条件を確認後、Claude.ai は `https://claude.ai/api/mcp/auth_callback` を allowed_redirect_uris に完全一致で設定します。allowed_origins には確認した HTTPS Origin だけを追加します。ChatGPTは実機確認に基づき、`https://chatgpt.com/connector/oauth/<id>`(`<id>` は1セグメント)を allowed_redirect_uris に、`https://chatgpt.com` を allowed_origins に設定できます。

ほかの提供元も、管理画面に表示される callback を同じように完全一致で足せば使えます(https・ワイルドカードなし。[設計 §5.2「提供元への対応」](mcp-gateway-design.md#提供元への対応一般形)の手順)。提供元ごとに参加者を分けるときは、参加者の `allowed_redirect_uris` に書きます。空でなければ全体のリストの代わりにその参加者だけに使われ、ほかの参加者はその callback で接続できません。確認済みの形(Claude.ai・ChatGPT)に当てはまらない値は、起動時に「is not a verified provider form」とログに出ます(拒否はしません)。値を管理画面と見比べてください。redirect の設定を変えたらサービスを再起動します。

既存の設定(全体の allowed_redirect_uris に Claude.ai の callback だけ)は、そのまま動きます。移行作業は要りません。

サービスの初回起動で作られる /var/lib/ajq-mcp (0700) を使います。mcp.db、SQLite の -wal・-shm、oauth.json、connect.json の所有者はすべて ajq-mcp です。root で直接 CLI を実行しないでください。稼働中も同じローカル DB を指定できます。WAL を使用し、書き込みの競合時は最大10秒待ちます。エラーの場合は成功とみなさず、所有者と競合を確認します。

事前登録ならユーザーが次の手順で client_secret を作成し、非公開の JSON から client_id とともにコネクタの設定画面へ入力します。DCR なら client_registration に dcr を許可し、new --oauth-client の行を省いて登録後24時間以内に一覧を確認します。

参加者が使える allowed_redirect_uris(参加者の値、なければ全体の値)が1件だけなら、その URI で登録されます。Claude 用と ChatGPT 用のように2件以上あるときは `--redirect-uri` が必須で、省くとエラーになります。値は参加者が使える URI に完全一致で含まれるものだけ受け付けます(それ以外はエラーで、ファイルも作られません)。`--redirect-uri` は `--oauth-client` とだけ併用できます。接続コードの発行(`--client-id`)は登録済みの URI をそのまま使い、その URI を参加者が使えないときはエラーになります(DCR で別の提供元が登録した ID を取り違えた場合など)。

参加者ごとの登録手順(`<id>` は ChatGPT コネクタ画面に表示される redirect_uri の1セグメント。実際の値を設定の allowed_redirect_uris に入れておきます):

```sh
# Claude.ai の参加者(例: alice)
sudo -u ajq-mcp -- "$ajq" mcp client new alice --oauth-client --redirect-uri https://claude.ai/api/mcp/auth_callback --out "$state/alice-oauth.json" --config "$cfg" --db "$state/mcp.db"
# ChatGPT の参加者(例: chatgpt)
sudo -u ajq-mcp -- "$ajq" mcp client new chatgpt --oauth-client --redirect-uri https://chatgpt.com/connector/oauth/<id> --out "$state/chatgpt-oauth.json" --config "$cfg" --db "$state/mcp.db"
```

作成後は `client list` の redirect_uri が意図した URI か確認してから、コネクタの設定画面へ client_id と client_secret を入力します。違う URI で登録してしまったとき(認可画面で redirect_uri_mismatch になる)は、既存登録の URI を変更する手段はありません。`client revoke` で参加者の認可を失効させ、正しい `--redirect-uri` で `client new --oauth-client` をやり直して、新しい client_id を使います。誤った登録は一覧に残りますが、その client_id に接続コードを発行しなければ使われません。コネクタ側も新しい client_id・client_secret に入れ替えます。

```sh
state=/var/lib/ajq-mcp
cfg=/etc/ajq-mcp/mcp.json
ajq=/usr/local/libexec/ajq-mcp/ajq
sudo -u ajq-mcp -- "$ajq" mcp client new chatgpt --oauth-client --out "$state/oauth.json" --config "$cfg" --db "$state/mcp.db"
sudo -u ajq-mcp -- "$ajq" mcp client list --config "$cfg" --db "$state/mcp.db"
```

一覧は登録 ID、参加者、転送先、秘密の有無を返します。ユーザーが接続先の登録 ID と転送先を照合し、下の CLIENT_ID を置き換えて接続コードを作ります。認可画面でユーザーが入力します。10分間有効で使い捨て、同じ ID で再発行すると旧コードは失効します。いずれの new も新規ファイル(0600)にだけ値を書き、標準出力は秘密値の SHA-256 のみです。使用後はファイルを安全に削除します。

```sh
sudo -u ajq-mcp -- "$ajq" mcp client new chatgpt --client-id CLIENT_ID --out "$state/connect.json" --config "$cfg" --db "$state/mcp.db"
```

切断時は `sudo -u ajq-mcp -- "$ajq" mcp client revoke chatgpt --config "$cfg" --db "$state/mcp.db"` で参加者の接続コードと認可を失効させます。登録自体は残ります。設定にない参加者名はエラーです。disabled の参加者も設定から削除する前に失効できます。継続停止には設定の当該参加者に disabled=true を指定します。管理コマンドは上流停止中にも使えます。DB の指定を誤ると別の DB が作られるため、サービスと同じパスを確認してください。

### ユーザーが行う写しの公開

実行承認と公開判断は別です。ユーザーが宛先、ジョブ ID、元の試行番号を照合し、外部に渡せる部分だけを UTF-8 の reviewed.txt に書きます。ユーザーの作業場所から次の install で専用 UID 所有のコピーを置きます。下の JOB_ID と試行番号を置き換えます。CLI は上流との照合を行いません。

```sh
sudo install -o ajq-mcp -g ajq-mcp -m 0600 -- reviewed.txt "$state/reviewed.txt"
sudo -u ajq-mcp -- "$ajq" mcp publish JOB_ID --client chatgpt --attempt 1 --from-file "$state/reviewed.txt" --config "$cfg" --db "$state/mcp.db"
```

専用 DB に写し、SHA-256、登録時刻、元の試行を記録します。同じ参加者・ジョブへの再登録は上書きです。外部には先頭8,000文字まで返します。

### ワーカーから AI CLI に渡す環境

ワーカーは PATH、HOME、ユーザー・ロケール・一時ディレクトリ、XDG、CODEX_HOME、CLAUDE_CONFIG_DIR、証明書のパス、Windows の基本環境など、明示した変数だけを引き継ぎます。agy の専用 HOME とファイル保存設定はアダプタが指定します。AJQ_*、API キー、トークン、プロキシ設定は引き継ぎません。CLI はワーカーの実行ユーザーで事前にログインしてください。成果物の保存先はプロンプトに含まれます。

ワーカーの認証には所有者だけが読める token_file (Unix では 0600) を推奨します。同じ OS ユーザーで動く CLI からのファイル読み取りは、環境変数の制限だけでは防げません。

### agy の端末コマンド(`agy.allow_commands`)

既定では agy のジョブは端末コマンドを一切実行できません(`command(*)` を拒否)。ワーカー設定の `"agy": {"allow_commands": true}` にすると、workspace_write のジョブに限り、`git status`・`git diff`・`git log`・`git show`・`git add`・`git commit`、`go test`・`go vet`・`go build`、`gofmt`、`node --check`、`ls`・`grep`・`cat` などを許可し、`git push`・`git remote`・`git config`・`go install`・`go run`・`rm`・`curl`・`ssh` などを拒否します。read_only のジョブは、この設定に関係なく端末コマンドを拒否します。

有効にする前に、そのホストで open-questions の U19 を確かめてください。agy のルールはコマンド先頭の一致で判定され、`git status && rm -rf x` のような複合コマンドが1つの文字列として照合されるため、許可リストだけでは危険なコマンドを防げない可能性があります。AppArmor が非特権ユーザー名前空間を制限するホスト(Ubuntu 24.04 の既定)では端末サンドボックスも使えず、ルールが唯一の制限になります。
