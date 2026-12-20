# ADR-0002: SQLite ドライバに modernc.org/sqlite を使う

- 状態: 採用(2026-12-20)

## 決定

SQLite(WAL モード)のドライバとして `modernc.org/sqlite` を使う。

## 理由

- cgo が要らないので、Windows・macOS 向けのクロスコンパイルが `GOOS=... go build` だけで済む。
- `mattn/go-sqlite3` は cgo が必要で、Windows 向けのビルドに C コンパイラが要る。
- DSN で `_txlock=immediate`、`_pragma=busy_timeout(...)`、`_pragma=journal_mode(WAL)` を指定でき、状態遷移をすべて `BEGIN IMMEDIATE` で直列化できる。
- `RETURNING` を使える SQLite の版(3.35 以上)を内蔵している。

## 影響

- 最新版は Go 1.26 以上が必要。
- 間接依存(`modernc.org/libc` など)が増える。`github.com/google/uuid` もこの間接依存として入るので、ジョブIDとセッションIDの生成に直接使う(依存は増えない)。
