# Git Workflow

## Commit Message Format

```
<type>: <description>

<optional body>
```

Types: feat, fix, refactor, docs, test, chore, perf, ci

Note: Attribution disabled globally via ~/.claude/settings.json.

## Pull Request Workflow

When creating PRs:
1. Analyze full commit history (not just latest commit)
2. Use `git diff [base-branch]...HEAD` to see all changes
3. Draft comprehensive PR summary
4. Include test plan with TODOs
5. Push with `-u` flag if new branch

## Pre-Implementation Check

実装を始める前に、`main` が最新であることを確認する:

```bash
# 直近にマージされた親ブランチが main より先に進んでいないか確認
git fetch origin
git log origin/main..origin/<親ブランチ名> --oneline
```

未マージコミットがあれば、先に main へ取り込む PR を作ってからブランチを切る。

✅ **Right**: fetch → 親ブランチの差分確認 → 差分があれば先にマージ → 実装開始
❌ **Wrong**: main が最新と思い込んで実装開始 → 古い UI/コードをベースに作業

## Feature Implementation Workflow

1. **Plan First**
   - Use **planner** agent to create implementation plan
   - Identify dependencies and risks
   - Break down into phases

2. **TDD Approach**
   - Use **tdd-guide** agent
   - Write tests first (RED)
   - Implement to pass tests (GREEN)
   - Refactor (IMPROVE)
   - Verify 80%+ coverage

3. **Code Review**
   - Use **code-reviewer** agent immediately after writing code
   - Address CRITICAL and HIGH issues
   - Fix MEDIUM issues when possible

4. **Commit & Push**
   - Detailed commit messages
   - Follow conventional commits format
