---
name: Claude コマンドボード
about: 'ターミナル不要で Claude に依頼する常設 Issue（1=N: 複数依頼を 1 つの Issue で管理）'
title: 'Claude コマンドボード'
labels: ['claude-command-board']
assignees: ''
---

<!--
このテンプレートで作成した Issue は削除せずに永続利用します。
pin して常にアクセスしやすい状態にしてください。
-->

**Status:** 運用中

このIssueはClaudeへの依頼を送る常設コマンドボードです。  
コメントに `@s:opus` と書いて改行後に依頼内容を記述するとClaudeが処理します。ターミナル不要。

## 使い方

```
# 親 Issue を作成する（ハイブリッド方式: description 要約 + first comment 元要望全文）
@s:opus
Issue作成。〇〇の機能について検討したい

# 調査・質問する
@s:opus
〇〇の実装はどうなっている？

# スラッシュコマンドを実行する（スラッシュコマンドのみ1行OK）
@s:opus /tasks   # タスク生成
@s:opus /sync    # issue 本文同期
```

## 注意事項

- このIssueを **原則 close しない**こと（常設 Issue のため）。ただし100件程度溜まったら **close → 新規作成を推奨**（turn cap リセット手段として有効）
- 1つのコメントで複数のIssue作成を依頼しない（1コメント = 1依頼）
- 依頼が完了しない場合は `@s:opus /retry` でリトライ可能
- ターミナルからの起票は従来どおり `/git:create-parent-issue` スキルを使用可

## 起票した Issue の記録

<!-- Claude が起票した Issue はここに追記されます -->

| # | タイトル | 作成日 |
|---|---------|--------|
