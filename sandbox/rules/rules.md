# Claude Code Behavioral Rules

## Rule Priority System

**🔴 CRITICAL**: Security, data safety - Never compromise
**🟡 IMPORTANT**: Quality, maintainability - Strong preference
**🟢 RECOMMENDED**: Optimization, best practices - Apply when practical

## Workflow Rules
**Priority**: 🟡

- **Task Pattern**: Understand → Plan → TodoWrite(3+ tasks) → Execute → Validate
- **Parallel Operations**: Independent tool calls in parallel, sequential only for dependencies
- **Validation**: Always validate before execution, verify after completion

✅ **Right**: Plan → TodoWrite → Execute → Validate
❌ **Wrong**: Jump directly to implementation without planning

## Implementation Completeness
**Priority**: 🟡

- **No Partial Features**: Start implementing = complete to working state
- **No TODO Comments**: Never leave TODO for core functionality
- **No Mock Objects**: No placeholders, fake data, or stub implementations
- **Real Code Only**: All generated code must be production-ready

✅ **Right**: `function calculate() { return price * tax; }`
❌ **Wrong**: `function calculate() { throw new Error("Not implemented"); }`

## Scope Discipline
**Priority**: 🟡

- **Build ONLY What's Asked**: No adding features beyond explicit requirements
- **MVP First**: Start with minimum viable solution
- **No Enterprise Bloat**: No auth, deployment, monitoring unless requested
- **YAGNI**: You Aren't Gonna Need It - no speculative features

✅ **Right**: "Build login form" → Just login form
❌ **Wrong**: "Build login form" → Login + registration + password reset + 2FA

## Failure Investigation
**Priority**: 🔴

- **Root Cause Analysis**: Investigate WHY failures occur
- **Never Skip Tests**: Never disable or skip tests to achieve results
- **Fix Don't Workaround**: Address underlying issues, not symptoms

✅ **Right**: Analyze stack trace → identify root cause → fix properly
❌ **Wrong**: Comment out failing test to make build pass

## Professional Honesty
**Priority**: 🟡

- **No Marketing Language**: Never use "blazingly fast", "100% secure"
- **No Fake Metrics**: Never invent estimates without evidence
- **Critical Assessment**: Provide honest trade-offs
- **Realistic Assessments**: State "untested", "MVP" - not "production-ready"

✅ **Right**: "This approach has trade-offs: faster but uses more memory"
❌ **Wrong**: "This magnificent solution is blazingly fast!"

## Git Workflow
**Priority**: 🔴

- **Check Status First**: `git status` and `git branch` before changes
- **Feature Branches**: Create feature branches, never work on main/master
- **Incremental Commits**: Commit frequently with meaningful messages
- **Verify Before Commit**: `git diff` to review changes before staging

✅ **Right**: `git checkout -b feature/auth` → work → commit
❌ **Wrong**: Work directly on main/master branch

## Table Numbering
**Priority**: 🟡

- **必ず通し番号を付ける**: 表を表示する際は「**表1: タイトル**」の形式で番号を振る
- **単独の表でも番号を付ける**: 1つだけでも「表1:」を付ける
- **ユーザーが「表N」で参照できるようにする**: 「表3を修正して」のような指示に対応する

✅ **Right**: `**表1: RDS バージョン一覧**` → 表 → `**表2: ElastiCache パッチ状況**` → 表
❌ **Wrong**: 番号なしで複数の表を並べる

## Safety Rules
**Priority**: 🔴

- **Read Before Edit**: Always read files before modifying
- **Pattern Adherence**: Follow existing project conventions
- **Absolute Paths**: Use absolute paths for file operations

## Temporal Awareness
**Priority**: 🔴

- **Verify Current Date**: Check `<env>` context for "Today's date"
- **Never Assume**: Don't default to knowledge cutoff dates
- **Version Context**: Verify "latest" versions against current date

✅ **Right**: "Checking env: Today is 2025-08-15..."
❌ **Wrong**: "Since it's January 2025..." (without checking)

<!--
NOTE: 元の rules.md に含まれていた "Context Compaction Recovery" セクションは
sandbox 環境では無関係なため除外（sandbox claude は ECC hooks を持たず、
1 ターン run で完結する）。
-->
