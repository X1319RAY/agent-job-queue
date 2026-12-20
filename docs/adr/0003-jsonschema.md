# ADR-0003: 出力スキーマの検証に santhosh-tekuri/jsonschema を使う

- 状態: 採用(2026-12-20)

## 背景

条件3(完了を AI の自己申告で判定しない)のため、ワーカーは CLI の出力を `output_schema` で検証する。レビュー結果(`verdict`、`issues`、`severity`)の形もスキーマで固定する。

## 決定

`github.com/santhosh-tekuri/jsonschema/v6` を使う。

## 理由

- JSON Schema の検証を自作すると、独自実装が大きくなり、仕様との食い違いも生まれやすい(条件2)。
- 純粋な Go で、外部への依存が無い。Draft 2020-12 などに対応している。

## 影響

- 依存が1つ増える。検証はワーカーだけが行う(サーバーは JSON の形だけを確認する)。
