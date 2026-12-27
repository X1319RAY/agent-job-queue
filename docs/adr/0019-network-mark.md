# ADR-0019: network の印と、push の認証の分離

- 状態: 採用(ユーザー決定 2026-12-27)

## 背景

- サーバーマシンのワーカーの設定(codex の `extra_args`)で、すべての Codex の書き込みジョブに `sandbox_workspace_write.network_access=true` と、`writable_roots` への `.git` が付いていた。
  - そのため、push の印(ADR-0016)が無くても、Codex のジョブが push できる可能性があった。git の認証ヘルパーと gh のログインが、ジョブからそのまま使えるため。
- 一方で、依存の取得や Web の調査など、push 以外でネットワークが要るジョブもある。

## 決定

- ジョブの印 `ops: ["network"]`(CLI は `ajq job submit --network`)を足す。
  - ネットワークを開くのは、`network` か `push` の印のあるジョブだけ。`push` は `network` を含み、両方は付けられない。
  - Codex:`workspace_write` のジョブに限り、`-c sandbox_workspace_write.network_access=true` を、そのジョブにだけ付ける。read_only の Codex には付けられない(400)。
  - Claude:`WebFetch` と `WebSearch` を、印のあるジョブでは許可し、ないジョブでは `--disallowedTools` で拒否する。どちらの permission でも付けられる。
  - agy には付けられない(400)。MCP の提案でも付けられない。
- network の印だけでは push できないようにする。git と gh の認証は、push の印のあるジョブにだけ渡す。
  - ほかのジョブでは、ワーカーが CLI の環境に次を入れる:
    - `GIT_CONFIG_COUNT=1`、`GIT_CONFIG_KEY_0=credential.helper`、`GIT_CONFIG_VALUE_0=`(空の値は、どの設定ファイルの認証ヘルパーもリセットする。URL ごとのヘルパーも含む。テストで確認)
    - `GH_CONFIG_DIR=<data_dir>/no-credentials`(空のディレクトリ)
    - `GIT_TERMINAL_PROMPT=0`
  - `GH_TOKEN` などは、もともと CLI の環境に渡していない(`childEnv` は許可した変数だけを渡す)。
- 承認:network の印だけでは、承認待ちにしない(下の A。2026-12-27 時点の既定)。
- Codex は `.git` に書く必要が無い(commit の印のジョブは、ワーカーがコミットする)。サーバーマシンの設定から外す(設定の変更なので、ユーザーが行う)。

## 守れないこと

- これは壁であって、サンドボックスではない。ジョブは認証ファイル(`~/.config/gh/hosts.yml` など)を直接読めるので、それを使って push しようとする AI は止められない。
  - 確実に止めるのは、ネットワークを閉じること(印のないジョブ)だけ。
- Claude にはネットワークのサンドボックスが無い。
  - 書き込みジョブで `Bash` を許可していれば、許可したコマンド(例:`go test`)が外に出ることは止められない。
  - サーバーマシンの設定では、Claude の書き込みジョブに `Bash` を許可していないので、ネットワークの経路は `WebFetch` と `WebSearch` だけになる。
- 未検証(open-questions U21):
  - Codex がサンドボックス内のコマンドに、ワーカーが入れた環境変数を渡すか(`shell_environment_policy`)。
  - Claude の `-p` で、`--disallowedTools` の `WebFetch` が確実に拒否されるか。

## 承認の選択肢

| 案 | 内容 | 長所 | 短所 |
| --- | --- | --- | --- |
| A(採用) | 承認は要らない(MCP は付けられない) | 確認が増えない | 取りに行った Web の内容に指示が仕込まれていた場合(プロンプトインジェクション)、ネットワークが開いたまま従う恐れがある |
| B | `jobs:approve` を持つ者(オーケストレーターを含む。上限の照合あり)が承認 | 機械の側で 1 段止まる | Muse に承認の権限を与えるまで(S3)は、ユーザーの確認が増える |
| C | push と同じく、持ち主だけが承認 | いちばん固い | 依存の取得のたびに、ユーザーの確認が要る |

## 帰結

- 印のない Codex の書き込みジョブはネットワークに出られなくなる。依存の取得が要るジョブは `--network` で積む。
- 本番に効かせるには、サーバーマシンの worker-dw.json の codex の `extra_args` から `network_access=true` と `.git` を外し、ワーカーを再起動する。
