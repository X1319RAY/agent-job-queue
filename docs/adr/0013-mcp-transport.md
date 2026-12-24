# ADR-0013 MCP の HTTP 入口を標準ライブラリで実装する

## 決定

M4 では公式 Go SDK v1.9.1 を依存に追加しない。対象版は R21 に従い 2025-11-25 に固定する。HTTP 上の JSON-RPC は initialize、ping、tools/list、tools/call に限定する。通知・応答は受理だけを行う。

## 確認と理由

本体から独立した Go モジュールで [v1.9.1](https://github.com/modelcontextprotocol/go-sdk/tree/v1.9.1) の NewStreamableHTTPHandler に Stateless と JSONResponse を指定し、ServerOptions.SupportedProtocolVersions を 2025-11-25 の一要素にした。httptest で initialize に 2025-11-25 と 2025-06-18 をそれぞれ提示すると、いずれも HTTP 200、application/json、応答の版は 2025-11-25 だった。どちらにも Mcp-Session-Id は無かった。

[streamable.go](https://github.com/modelcontextprotocol/go-sdk/blob/v1.9.1/mcp/streamable.go) の Stateless はセッションヘッダーを読み書きせず、GetSessionID も呼ばない。状態を持つモードは会話状態を保持する。いずれも §3.2 の要件を単独では満たさない。SDK の外側でセッションと認証の検証を実装する必要が残るため、設計書 §3.3 の代替案を選んだ。

ハンドラーごとにランダムな鍵を生成し、参加者・認証主体と乱数を HMAC-SHA256 で結び付ける。初期化後は版とセッションの両ヘッダーを必須にする。鍵の再生成や主体の変更で検証に失敗すれば 404。Bearer は毎回検証する。版の移行時は初期化・認可・通知・セッションの互換性を改めて確認する。

## ライセンスと再検討

R20 により [LICENSE](https://github.com/modelcontextprotocol/go-sdk/blob/v1.9.1/LICENSE) の移行期間中の Apache-2.0 と MIT の混在は許容済み。採用する場合は対象版を固定し、配布時に両ライセンスの条文、著作権表示、該当する NOTICE と変更表示を維持する。仕様以外の文書を転用する場合は CC-BY-4.0 の帰属・変更表示も確認する。更新ごとにライセンスと依存先の条件を確認し、条件が変われば更新前に再判断して ADR に残す。セッションの要件か SDK の機能が変われば上の試験を再実施する。
