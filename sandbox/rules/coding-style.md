# Coding Style

## Shell Script (CRITICAL)
**Priority**: 🔴

ユーザーのシェルは **zsh**。シェルスクリプトは `#!/bin/zsh` で記述する。

✅ **Right**: `for i in $(seq 1 $total)`, `${(s:,:)var}`, zsh 配列（1始まり）
❌ **Wrong**: `${!array[@]}`, `read -ra`, `declare -A`, bash 配列（0始まり）

## Immutability (CRITICAL)

ALWAYS create new objects, NEVER mutate existing ones:

```
// Pseudocode
WRONG:  modify(original, field, value) → changes original in-place
CORRECT: update(original, field, value) → returns new copy with change
```

Rationale: Immutable data prevents hidden side effects, makes debugging easier, and enables safe concurrency.

## Temporary Files in /tmp (CRITICAL)
**Priority**: 🔴

`/tmp` に一時ファイルを作るときは、固定ファイル名を使わず **必ずユニークな名前**にする:

- カレントディレクトリ名 + PID を付与: `/tmp/<name>-$(basename $PWD)-$$.md`
- または `mktemp` を使う: `mktemp /tmp/<prefix>-XXXXXX`

✅ **Right**: `/tmp/pr-body-myrepo-12345.md`
❌ **Wrong**: `/tmp/pr-body.md`

### Bash ツールをまたいだ `$$` 参照の禁止 (CRITICAL)

Claude Code の Bash ツールは呼び出しごとに **別の新規サブシェル** で実行される。
`$$` はそのシェルの PID を返すため、**複数の Bash 呼び出しをまたいで `$$` を再利用するとファイルが見つからない**。

```bash
# ❌ NG: 2回の Bash 呼び出しで $$ の値が変わる
# 呼び出し1: /tmp/pr-body-myrepo-1234.md を作成
cat > /tmp/pr-body-$(basename $PWD)-$$.md <<'EOF'
content
EOF

# 呼び出し2: $$ = 5678 に変わっているため存在しないパスを参照
gh pr create --body-file /tmp/pr-body-$(basename $PWD)-$$.md
# → open /tmp/pr-body-myrepo-5678.md: no such file or directory
```

**複数の Bash 呼び出しにまたがる場合の代替手段:**

1. **Write ツールでユニークなパスを先に決め、Bash から同じパスで参照**（推奨）
   ```
   Write("/tmp/pr-body-myrepo-20260508.md", content)
   Bash("gh pr create --body-file /tmp/pr-body-myrepo-20260508.md")
   ```
   Write ツールはシェル外で実行されるため `$$` は使えないが、
   呼び出し前にユニーク名（ディレクトリ名 + 日付等）を決め打ちすれば良い。

2. **1回の Bash 呼び出し内で `&&` を使って完結させる**
   ```bash
   cat > /tmp/pr-body-$(basename $PWD)-$$.md <<'EOF'
   content
   EOF
   gh pr create --body-file /tmp/pr-body-$(basename $PWD)-$$.md
   ```

✅ **Right**: Write ツール + 呼び出し前に決めたユニークパス、または1回の Bash 内で完結
❌ **Wrong**: 複数の Bash 呼び出しをまたいで `$$` を参照する

## File Organization

MANY SMALL FILES > FEW LARGE FILES:
- High cohesion, low coupling
- 200-400 lines typical, 800 max
- Extract utilities from large modules
- Organize by feature/domain, not by type

## Error Handling

ALWAYS handle errors comprehensively:
- Handle errors explicitly at every level
- Provide user-friendly error messages in UI-facing code
- Log detailed error context on the server side
- Never silently swallow errors

## Input Validation

ALWAYS validate at system boundaries:
- Validate all user input before processing
- Use schema-based validation where available
- Fail fast with clear error messages
- Never trust external data (API responses, user input, file content)

## Code Quality Checklist

Before marking work complete:
- [ ] Code is readable and well-named
- [ ] Functions are small (<50 lines)
- [ ] Files are focused (<800 lines)
- [ ] No deep nesting (>4 levels)
- [ ] Proper error handling
- [ ] No hardcoded values (use constants or config)
- [ ] No mutation (immutable patterns used)
