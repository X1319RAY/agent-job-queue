# ADR-0007: 実行するワーカーをジョブで指定する(target_worker)

- 状態: 採用(2026-12-21)
- 関係: [docs/tasks/per-machine-participants.md] の案 A、[ADR-0006](0006-browser-ui.md)

## 背景

DW(dynabook-white、Linux、サーバーと同じマシン)でも Claude Code を使えるようにすると、claude のジョブを MV(Windows)と DW のどちらが claim するか決まらない。
作業ディレクトリは片方のマシンにしか無いので、違う方が claim すると `forbidden_workdir` で失敗する。
区別したいのは CLI の種類ではなく、実行する場所(ワーカー)である。プロジェクトは `workdir`、セッションは `agent_session_id` で既に表せている。

## 決定

- ジョブに `target_worker` を持たせ、claim の条件に「`target_worker` が NULL か、claim するワーカー名と同じ」を使う。
- 列は新しく足さず、既存の `pin_worker` を `target_worker` に改名して一本化する(マイグレーション 0003、値はそのまま)。
  `pin_worker` は子ジョブの固定だけに使っていて、条件は同じだったため。子ジョブには、ルートの `target_worker`、無ければルートを実行したワーカーを入れる(今までと同じ)。
- 登録時に、worker スコープを持つトークンの名前でなければ 400 にする。サーバーは tokens.json からワーカーを知っている。警告付きで受けると、ジョブが誰にも claim されずに残るため。
- ワーカーの表示名(MV / DW)は、tokens.json の各トークンの `display_name` に書く。`GET /workers` で返す。
  トークン名を mv-worker / dw-worker に変える案もあった。しかし、Windows のワーカーのトークンファイルと設定を作り直す必要があり、過去のジョブの `lease_owner` とも合わなくなるので採らなかった。
  ワーカーの設定に `display_name` を持たせる案は、ワーカーが一度も接続していないと名前が分からないので採らなかった。

## 結果

- `target_worker` を省いたジョブは、今までどおり、どのワーカーでも claim できる。Muse の今の投入はそのまま動く。
- 指定したワーカーがその `agent` を持たないと、ジョブは進まない。サーバーは、ワーカーが claim のときに名乗る `agents` と最後に連絡した時刻をメモリに持ち(`GET /workers`)、画面はそれを見て ⚠ を出す。
  登録を拒みはしない(再起動直後やワーカーが止まっている間も、先に登録しておけるように)。
- 追記(2026-12-21): `target_worker` を書き忘れたジョブが、作業ディレクトリの無いワーカーに渡って失敗しないよう、ワーカーは claim のときに `allowed_workdirs` を送り、サーバーは `workdir` がその中にあるジョブだけを渡す。
  比較はパスの文字列だけで行い、シンボリックリンクの解決と最終的な判断はワーカーの `checkWorkdir` に残す。送らない古いワーカーは今までどおり絞り込まない。
- 画面は担当を「Claude@MV」の形で出す(実行済みなら実行したワーカー、未実行なら指定先、無ければ「—」)。
