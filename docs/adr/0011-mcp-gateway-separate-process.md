# ADR-0011: MCP ゲートウェイを別プロセス(`ajq mcp`)にする

- 状態: 提案(2026-12-24。Reed の判断待ち)
- 関係: [mcp-gateway-design.md](../mcp-gateway-design.md)、[ADR-0001](0001-go-single-binary.md)、[ADR-0005](0005-worker-runs-as-everyday-user.md)、[ADR-0012](0012-delegated-approval.md)

## 背景

ChatGPT や Claude.ai の外部チャット AI から、公式のリモート MCP コネクタでジョブを登録できるようにする(2026-12-24、Reed の決定)。
コネクタは提供元のサーバーから接続してくるので、公開の HTTPS の入口が要る。今の ajq server は tailnet の内側だけで待ち受け、守りはトークンだけである。

## 決定

- 同じバイナリの別サブコマンド `ajq mcp serve` を、別プロセスとして動かす。公開するのはこのプロセスの口(`/mcp`、`/oauth/`、`/.well-known/…`)だけで、ajq server は公開しない。
- ゲートウェイは ajq server を HTTP で呼ぶ。参加者(MCP クライアント)ごとに上流の ajq トークンを持ち、そのスコープは `jobs:propose` と `jobs:read` だけにする。余分なスコープがあれば起動しない。
- MCP クライアントの認証は、ゲートウェイ自身が兼ねる最小の OAuth 2.1 認可サーバーで行い、許可は Reed が作る使い捨ての接続コードで参加者に結び付ける。

## 理由

- 承認必須を、ゲートウェイのコードではなく ajq server のスコープで強制できる(`jobs:propose` だけのトークンの登録は必ず承認待ち)。
- 公開面に承認 API や画面が載らない。外部連携だけを止めたいときは、このプロセスを止めればよい。
- 「`internal/store` だけが DB に触る」「会話層は `POST /jobs` と `GET /jobs/{id}` で足りる」という既存の設計に沿う。

## 影響

- systemd のユニットが1つ増え、参加者ごとの上流トークンを用意する手間がある。
- ゲートウェイ用の SQLite(`mcp.db`)を別に持つ。
- 上流トークンの `jobs:read` は全ジョブを読めるので、「自分のジョブだけ」はゲートウェイで絞る(サーバーでの強制は後の課題)。
- 他の人や外部のシステムからの依頼を受ける使い方になるため、ADR-0005 の「見直す」条件に当たる。承認必須と作業場所・permission の上限で受け止める。
