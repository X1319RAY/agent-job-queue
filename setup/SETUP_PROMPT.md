# セットアッププロンプト

各マシンで、AI エージェント(Claude Code、Codex など)に次の枠内を渡してください。
人が自分でセットアップする場合も、同じ手順を上から順に読めば進められます。

---

```text
あなたは agent-job-queue (ajq) を、このマシンにセットアップする担当です。
リポジトリのルートで作業しています。次の順で進めてください。

1. 読む
   README.md、AGENTS.md、docs/operations.md、setup/ 以下のファイルを読む。
   local/ に環境のメモ(environment.yaml 以外も)があれば読む。

2. 環境記録を用意する
   - local/environment.yaml があれば読み、progress から続きを判断する。
   - 無ければ setup/environment.template.yaml を local/environment.yaml にコピーし、
     質問(Q1〜Q16)を私に聞いて記入する。
     * 一度に聞くのは 3〜4 問まで。関係する質問をまとめる。
     * このマシンで調べられることは先に調べ、既定値として提案する
       (hostname、OS、`tailscale ip -4`、`tailscale status`、claude / codex の場所とバージョン)。
     * 他のマシンの情報(例: Windows の hostname)は、分からなければ null のままにして先に進む。
   - 記入が終わったら、内容を短くまとめて私に確認してもらう。

3. このマシンの役割を決める
   hostname を environment.yaml と照らして、server / worker / 両方 のどれかを判断する。
   topology.kind に対応する手順書を開く:
     single_machine      → setup/topology-single-machine.md
     server_plus_workers → setup/topology-linux-server-windows-worker.md
   (OS の組み合わせが手順書と違う場合は、近い手順書を読み替え、違いを notes に書く)

4. 手順書の、このマシンの役割に当たる手順だけを、上から順に実行する
   - 各手順の「確認」を実行して、通ったら progress.done に記録する。
   - 設定ファイル(tokens.json、worker.json)は environment.yaml の値から作る。tokens.json のトップレベルに `"version":1` を置く。`jobs:approve` には質問票で明示した所有者の `"approve_unlimited":true` または [代理承認の上限](../docs/api.md) の片方だけを設定する。
   - 失敗したら、原因と試したことを notes に書き、私に報告して止まる。

5. 最後に、手順書の「動作確認」を実行し、結果と progress.next を報告する。

守ること:
- トークンの値を、画面・会話・ログに一度も出さない。
  * ai_operator.may_handle_tokens が true なら、トークンを使うマシンの上で
    `ajq token new --out <token_file>` を実行する(値はファイルにだけ書かれ、sha256 だけが表示される)。
    sha256 をサーバーの tokens.json に書く。トークンファイルは別のマシンに運ばない(運ぶのは sha256 だけ)。
  * false なら、私に `ajq token new --out <token_file>` を実行してもらい、sha256 だけを受け取る。
- environment.yaml とトークンファイルを git にコミットしない。local/ の中身(.gitkeep と見本を除く)は git の管理対象外。
- このマシンの構成や運用の状況(ホスト名、接続した AI など)は local/ にメモし、コミットされるファイルには書かない。
- ai_operator で false になっている操作(sudo、ファイアウォール・ACL、git push)は、
  実行するコマンドを示して、私の許可を得てから行う。
- サーバーを 0.0.0.0 で待ち受けさせない。インターネットに公開しない(Tailscale Funnel / Serve も使わない)。
- ワーカーの設定に危険なフラグ(--dangerously-skip-permissions、bypassPermissions、
  --dangerously-bypass-approvals-and-sandbox、--full-auto)を入れない。
- 手順書に無いことをするときは、理由を説明してからにする。
```

---

## 補足

- 2台目以降のマシンでは、1台目で作った `local/environment.yaml` をそのマシンのリポジトリにコピーしてから、同じプロンプトを渡します(git の管理対象外なので、手でコピーします)。そのマシンでの作業が終わったら、更新された progress を1台目にも戻しておくと、全体の状態が一か所で分かります。
- 手順の ID(S1、W1 など)は、手順書ごとに決まっています。progress にはこの ID で記録します。

## 任意の MCP 連携

質問票の mcp_gateway が requested=true の場合も、通常のセットアップでは希望と接続先だけを記録します。DW 上の専用 UID とシステムサービスが必要です。Windows ワーカーや普段のユーザーサービスには追加しません。[運用手順](../docs/operations.md#mcp-ゲートウェイの運用)に沿って Reed が上流資格情報を用意し、M7 の隔離と承認境界を確認します。許可リストは空から開始します。接続コードと client_secret の作成・入力、確認済みの写しの公開は Reed が行います。秘密値を質問票や会話に記録しません。
