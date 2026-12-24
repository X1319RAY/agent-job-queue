# ADR-0012: 上限付きで Muse に承認を任せる(代理承認)

- 状態: 採用(2026-12-24、Reed。ただし段階 1 への移行は M7 の分離の確認が通ってから)
- 関係: [mcp-gateway-design.md](../mcp-gateway-design.md) §6、[ADR-0011](0011-mcp-gateway-separate-process.md)、[muse-integration.md](../muse-integration.md)

## 背景

MCP 経由の外部 AI のジョブはすべて承認待ちになる。全件を Reed が承認するのは手間が大きいので、
Muse のトークンで承認できるようにする方向が決まった(2026-12-24、Reed)。
今の運用ルールは「承認と取り消しは人間に残す(Muse が試すと 403)」(muse-integration.md)であり、これを変える。

## 決定

- tokens.json のトークンに任意の `approve_limits`(`requesters`、`permissions`、`require_reason`)を足す。これがあるトークンは、その範囲のジョブしか承認できない(サーバーが 403 で強制)。
- どのトークンも、自分が登録したジョブは承認できない。
- 代理承認は、Muse の既存のトークン(`muse`、`jobs:create`)ではなく、別のトークン `muse-approver`(`jobs:read` + `jobs:approve` + `approve_limits`)で行う。`approve_limits` を持つトークンに登録の権限(`jobs:create`、`jobs:propose`)などがあれば、サーバーは起動しない。
- 外部依頼を読んで承認する処理は、シェルの無い別の SSH 鍵(強制コマンド `ajq-approve-gate`)だけを持つ実行環境で動かし、`muse` のトークンに届かないようにする。注入された承認の処理が、対象外の依頼を Muse 自身のジョブとして承認なしで登録する迂回を塞ぐため。専用の OS ユーザーは作らない。
- 承認に `basis`(`manual` か `auto:<規則名>`)と `reason` を付けられるようにし、`job_events` の `approved` に残す。
- 導入は段階 0(`muse-approver` に `jobs:approve` を与えない。全件 Reed)から始め、段階 1 で `approve_limits.permissions: ["read_only"]`、`requesters` に MCP の参加者だけを入れて与える。段階 1 に進むのは、実行環境の分離を実機で確かめてから。
- 承認するかどうかの基準は Muse 側の文書に置き、Reed が決める。サーバーの上限は Muse が何を判断しても超えられない。
- 取り消し(`jobs:cancel`)は今までどおり人間だけ。

## 理由

- 承認と登録の資格情報を同じ実行環境に置くと、承認の上限は登録で迂回できる。上限が意味を持つのは、承認の処理から登録の権限に届かないときだけである。
- 上限を Muse の判断ではなく、Reed だけが変えられるサーバーの設定に置くと、Muse が注入されたり誤ったりしても被害の範囲が決まる。
- 理由と根拠が追記専用の記録に残るので、Reed への通知と後からの監査ができる。

## 影響

- read_only のジョブでも、ワーカーのユーザーが読めるファイルの内容を結果として外部 AI に返しうる。read_only の自動承認は無害ではない前提で基準を作る。
- muse-integration.md の「承認と取り消しはできない」の記述を、段階 1 に移るときに改める。
