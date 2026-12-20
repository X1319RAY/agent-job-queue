# AI に任せるセットアップの質問票と手順書

## 目的
セットアップを AI エージェントに任せられるように(人が自分で行う場合も同じ手順を使えるように)、構成の聞き取り・環境の記録・構成ごとの手順をファイルにする。

## 変更内容
- `setup/environment.template.yaml`: 質問票(Q1〜Q16)を兼ねた環境記録のひな形。記入済みの `setup/environment.yaml` は git の管理対象外。進み具合(progress)もここに記録し、別のマシンや別のセッションで再開できるようにした。
- `setup/SETUP_PROMPT.md`: 各マシンで AI に渡すプロンプト。聞き取り → 役割の判定 → 手順書の実行 → 動作確認の順。トークンを作らない・表示しない、sudo・ACL・push は許可を得る、などの制約付き。
- `setup/topology-linux-server-windows-worker.md`: 手順 S1〜S6(Linux サーバー)、W1〜W7(Windows ワーカー)、V1〜V2(動作確認)。
- `setup/topology-single-machine.md`: 手順 M1〜M5。
- README、AGENTS.md、docs/operations.md からのリンク。`.gitignore` に `setup/environment.yaml`。

## テスト
- コードの変更なし。`environment.template.yaml` が YAML として読めることを確認した(python3 yaml.safe_load)。
- `setup/environment.yaml` が git に無視されることを `git check-ignore` で確認した。

## 判断したこと・未解決事項
- 質問票とひな形は1ファイルにまとめた(2つに分けると食い違うため)。形式は、構造を保ててコメントも書ける YAML にした。
- `policy` はサーバーの設定ではなく、ジョブ JSON の既定値として扱う。レビュー担当の対応(claude⇔codex)は、今のサーバーでは固定。
- Windows の手順(W2 の .exe の場所、W4 の icacls、W7 のタスクスケジューラー)は未検証。フェーズ2の試運転で確かめる。
