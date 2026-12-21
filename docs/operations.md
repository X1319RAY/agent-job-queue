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

トークンは、それを使うマシンの上で作り、ファイルに直接書きます。値は表示されません。

```bash
ajq token new --out ~/.config/ajq/reed.token          # 人用。ajq job は AJQ_TOKEN_FILE で使う
ajq.exe token new --out C:\ajq\win-worker.token       # ワーカー用(そのワーカーのマシンで)
```

表示された `sha256:` の値だけを、サーバーの `tokens.json` に書きます。sha256 は秘密ではないので、マシン間で運んでかまいません。トークンファイルそのものは運びません。
`--out` を付けない `ajq token new` は、トークンの値を画面に表示します(手で配る場合用)。
書式は `examples/tokens.example.json` を参照してください(スコープは [api.md](api.md#スコープ))。
トークンファイルを手で変更したら、サーバーを再起動します(画面から変えたワーカーの設定は、再起動なしで効きます。下の「画面からワーカーの設定を変える」)。

ワーカーのトークンには、`display_name` に人が呼ぶマシンの名前を書きます(例: `win-worker` → `MV`、`ubuntu-worker` → `DW`)。
ブラウザ画面は、担当を「Claude@MV」のように出します。トークン名(ワーカー名)は変えずに済みます。
トークン名は、ジョブの `target_worker` や `lease_owner` に入る名前です。

ワーカーのトークンには、`workdirs` にそのワーカーの `allowed_workdirs` と同じフォルダーも書きます。
`target_worker` の無いジョブは、登録時に、`workdir` を `workdirs` に持つただ1つのワーカーに割り当てられます。
こうして、同じ OS で同じフォルダー構成のマシンが2台あっても、どちらが実行するかが登録の時点で決まります。

- 2つ以上のワーカーに当てはまる `workdir` は、登録が 400 になります。`target_worker` で指定してください。
- どのワーカーにも当てはまらない `workdir` も 400 です。ただし、`workdirs` を書いていないワーカーが1つでもあれば、今までどおり実行先を決めずに受け付けます(移行用)。
- `target_worker` を指定したときも、そのワーカーに `workdirs` があれば、`workdir` がその中にあるかを確かめます。
- 再開(resume)のジョブは、`target_worker` が無ければ、そのセッションを前に実行したワーカーに割り当てます。セッションはそのマシンにしか無いためです。
- 比較はパスの文字列で行います。Windows のパスは大文字小文字と `\`/`/` を区別しません。

```json
{"name": "win-worker", "display_name": "MV", "workdirs": ["C:\\ajq\\work"], "sha256": "...", "scopes": ["worker"]}
```

### 画面からワーカーの設定を変える

画面上部のワーカーのバッジを押すと、「ワーカー」の画面が開きます。

- ワーカーごとに、サーバーの `workdirs`(振り分け先)と、ワーカーが問い合わせのときに報告した `allowed_workdirs`(各マシンの設定ファイルの値)を並べて出します。
- ずれていれば ⚠ で知らせます(上部のバッジにも ⚠ が付きます)。
  - 「振り分けても実行されず待ち続けます」: サーバーの `workdirs` にあって、ワーカーが許可していないフォルダー。
  - 「サーバーが振り分けません」: ワーカーが許可していて、サーバーの `workdirs` に無いフォルダー。そこを指すジョブは登録が 400 になります。
- `admin` スコープを持つトークンなら、表示名と `workdirs` をその場で変えられます(「allowed_workdirs を写す」で、報告された値をそのまま入れられます)。保存すると tokens.json に書き戻し、すぐに振り分けに効きます。
- ワーカーの `allowed_workdirs` は、ここからは変えられません。各マシンの設定ファイルを直して、ワーカーを再起動します(ワーカーが実行前にする最後の確認なので、リモートからは変えない設計です)。
- `admin` は、管理する人のトークンにだけ付けます(画面を開くには `jobs:read` も要ります)。依頼主の AI やワーカーには付けません。

```json
{"name": "reed", "sha256": "...", "scopes": ["jobs:read", "jobs:create", "jobs:approve", "jobs:cancel", "admin"]}
```

## サーバー(Ubuntu)

### 手動で起動する

```bash
ajq server --db /var/lib/ajq/ajq.db --tokens /etc/ajq/tokens.json --listen 100.x.y.z:8080
```

- `--listen` の既定は `127.0.0.1:8080` です。Tailscale のIP(`tailscale ip -4`)を指定して、**tailnet の内側だけで**待ち受けます。`0.0.0.0` は使いません。
- `--lease` の既定は 2 分です。ワーカーの `heartbeat_seconds` は、その 1/4 程度(30 秒)にします。
- DB は WAL モードです。バックアップは `sqlite3 ajq.db ".backup backup.db"` で取ります(`-wal` ファイルを含めた整合が取れます)。

### systemd

普段使いのユーザーの、systemd ユーザーサービスとして動かします。sudo も専用ユーザーも要りません([ADR-0005](adr/0005-worker-runs-as-everyday-user.md))。
ユニットの例は `deploy/systemd/` にあります(既定のパスは `~/.local/bin/ajq`、`~/.local/share/ajq/ajq.db`、`~/.config/ajq/tokens.json`)。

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
- Tailscale Funnel / Serve でインターネットに公開しないでください(このフェーズの条件)。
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

## ワーカー(Linux。例: DW = dynabook-white)

サーバーと同じマシンでもワーカーを動かせます。`examples/worker.dw.example.json` が元です。

- `agents` に `claude` を加えると、claude のジョブも受けます。
- 実行先は、登録時に tokens.json の `workdirs` から決まります([トークン](#トークン)の節)。例: `"workdirs": ["/home/me/ajq/work"]`(ワーカーの `allowed_workdirs` と同じ)。
- 加えて、ワーカーは claim のときに `allowed_workdirs` をサーバーに送り、サーバーはその中に `workdir` があるジョブだけを渡します。実行先の決まっていない古いジョブが、フォルダーの無いマシンで失敗するのを防ぎます。
  古いワーカーは `allowed_workdirs` を送らないので、この絞り込みが効きません。サーバー → 各ワーカーの順に更新します(古いサーバーは新しいワーカーの claim を 400 で拒みます)。
- `allowed_workdirs` には、そのマシンの作業ディレクトリだけを書きます。
- `server_url` は、サーバーの `--listen` のアドレスにします。Tailscale のアドレスだけで待ち受けているときは、同じマシンでも `127.0.0.1` ではつながりません。
- `claude.command` と `codex.command` は絶対パスで書きます(`which claude`)。systemd や cron から起動すると、`PATH` に `~/.local/bin` が入らないことがあるためです。
- トークンの `display_name` を `DW` にしておくと、画面で「Claude@DW」と出ます。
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
- 省くと、登録時に `workdir` から実行先が決まります(tokens.json の `workdirs`)。決まらないときは 400 です。
  どのワーカーにも `workdirs` が無い設定では、今までどおり、その `agent` を持つどのワーカーでも実行でき、画面では「Claude@—」と出ます。
- 存在しないワーカー名は、登録時に 400 になります。
- 画面上部のバーに、ワーカーごとの接続状態と受け付けている担当が出ます(例: 「● MV claude・codex」「○ DW 未接続」)。接続中とは、2 分以内に問い合わせかハートビートがあったことです。
- 新規ジョブの画面と、承認待ち・実行待ちのジョブの詳細には、今つながっているワーカーで実行できるかどうかが出ます。指定先が未接続のときや、指定先がその担当を受け付けていないときは、⚠ で知らせます。登録や承認は止めません。
- レビューと修正のジョブは、ルートと同じワーカーで実行されます。
- 画面の表示は「担当@環境」です。実行済み・実行中なら実際に実行したワーカー、未実行なら指定先、指定が無ければ「—」です。ツールバーの「すべての環境」で絞り込めます。承認の確認ダイアログにも実行環境が出ます。

## よく使う操作

```bash
export AJQ_URL=http://100.x.y.z:8080 AJQ_TOKEN_FILE=~/.config/ajq/reed.token
ajq job submit -f job.json                 # 登録
ajq job submit -f job.json --require-approval
ajq job submit -f job.json --target-worker ubuntu-worker   # DW だけで実行させる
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
- 表示できるもの: ジョブ一覧(状態のチップで絞り込み、検索、5 秒ごとの自動更新)、ジョブ詳細(回答、成果物、プロンプト、結果、エラー)とイベント、ワークフロー単位の表示、エージェントの一時停止状態。
- 承認待ちの件数は、「承認待ち N」のチップとタブのタイトル(`(N) ajq キュー`)に出ます。チップを押すと、承認待ちだけを表示します。
- 各ジョブに「誰から誰へ」のバッジが出ます(例: 「Ⓜ muse → Co Codex [MV]」)。
  - 左は依頼主です。丸いアイコンで、reed は青、muse は紫です。レビューと修正のジョブは「⚙ 自動」です。
  - 右は担当と環境です。担当は角丸のアイコンで、Claude は橙、Codex は緑です。
  - 環境(ワーカー)は、表示名を枠で囲んだ横長のバッジです(例: MV は青、DW は赤)。色はトークン名から決まるので、ワーカーを増やしても毎回同じ色です。画面上部の接続状態にも同じ色で出ます。
  - 実行先が未定のジョブは、環境が「未定」と点線で出ます([実行環境を指定する](#実行環境ワーカーを指定する))。
  - ほかの名前の色は、名前から決まった色が毎回同じように付きます。
- スマホでも使えます。一覧のジョブをタップすると、詳細が全画面で開きます。戻る操作か「✕」で閉じます。承認待ちの行の「承認」ボタンは、行の中から押せます。
- キー操作: `j`/`k`(または `↓`/`↑`)で選択を移動、`Esc` で詳細を閉じる、`/` で検索、`r` で更新、`n` で新規ジョブ、`a` で承認(確認あり)、`?` で説明を表示。
- トークンに `jobs:approve` があれば `awaiting_approval` のジョブの行と詳細欄に「承認」、`jobs:cancel` があれば終わっていないジョブに「取り消し」のボタンが出ます。どちらも確認ダイアログの後に実行します。CLI の `ajq job approve` / `ajq job cancel` と同じ操作です。
- 承認すると、エージェントが実際に動き出します。承認する前に、詳細欄でプロンプト・permission・mode を確かめます。
- トークンに `jobs:create` か `jobs:propose` があれば、「新規ジョブ」でジョブを登録できます。「承認待ちで登録する」が既定でオンです(`jobs:propose` だけのトークンは常に承認待ち)。詳細欄の「複製して新規」は設定とプロンプトを写し、「続きを依頼」は同じセッションを再開します(セッションは作ったマシンにしか無いので、別のマシンのワーカーが受け取ると失敗します)。
- トークンは、既定ではそのタブの `sessionStorage` にだけ保存され、タブを閉じると消えます。ログイン時に「このブラウザに記憶する」を選ぶと `localStorage` に保存され、次からは入力不要です。共用の PC では選ばないでください。「トークンを消す」で両方から消えます。Cookie は使いません。
- 画面はサーバーと同じアドレスで待ち受けるので、tailnet の内側からだけ開けます。HTTP のままなので、tailnet の外に公開しません。
