#!/bin/zsh
# update-status-descriptions.sh — Projects v2 Status field の各 option に description を設定する
#
# 概要:
#   Projects v2 Status field の各 option に 1 行要約 + docs リンクの description を設定する。
#   正のソース: docs/status-lifecycle.md（詳細はそちらを参照）
#
# 実行要件:
#   - GH_TOKEN に "project" スコープを持つ PAT が必要
#       Fine-grained PAT: 対象リポジトリオーナーの Organizations → Projects → Read & Write
#       Classic PAT: `project` スコープ
#   - gh CLI (https://cli.github.com/) がインストール済みであること
#   - python3 がインストール済みであること
#
# 使い方:
#   # dry-run (変更対象の一覧表示のみ, デフォルト)
#   ./scripts/projects/update-status-descriptions.sh
#
#   # 実際に description を更新
#   ./scripts/projects/update-status-descriptions.sh --execute
#
# idempotent:
#   既に正しい description が設定済みの option は更新しない。
#   2 回実行しても「変更不要」と表示される。
#
# 対象外:
#   - Discussion / Tasks option — #715 / #716 完了後に撤去予定のため description を設定しない
#   - no status — Projects v2 仕様上 description を持たない仮想 option のため対象外

set -euo pipefail

# ── 定数 (retag-status.sh と同期) ───────────────────────────────────────────
readonly PROJECT_ID="PVT_kwHOADGAFs4BWfYu"
readonly STATUS_FIELD_ID="PVTSSF_lAHOADGAFs4BWfYuzhRzN14"

# ── 各 option の目標 description (正のソース: docs/status-lifecycle.md) ────────
# 形式: "1 行要約。詳細: docs/status-lifecycle.md"
readonly DESC_BACKLOG="議論中 / 実装待ち。bot は IssueOps として touch する。詳細: docs/status-lifecycle.md"
readonly DESC_COMMANDS="コマンドボード (#350) 用 Q&A スレッド。詳細: docs/status-lifecycle.md"
readonly DESC_READY="人間が実装開始を判定。Poller が runner を起動する。詳細: docs/status-lifecycle.md"
readonly DESC_IN_PROGRESS="runner 実行中。bot は touch しない。詳細: docs/status-lifecycle.md"
readonly DESC_IN_REVIEW="PR open 中。bot は PROps として review 駆動。詳細: docs/status-lifecycle.md"
readonly DESC_DONE="マージ完了の終端 status。詳細: docs/status-lifecycle.md"
readonly DESC_FAILED="PR が merge されず close。bot.retry で Backlog に戻す。詳細: docs/status-lifecycle.md"

# ── 引数解析 ────────────────────────────────────────────────────────────────
DRY_RUN=true
for arg in "$@"; do
  [[ "$arg" == "--execute" ]] && DRY_RUN=false
done

if $DRY_RUN; then
  echo "[dry-run] 変更対象の列挙のみ実行します。実際に変更するには --execute を付けてください。"
else
  echo "[execute] Status option の description を更新します。"
fi
echo ""

# ── 現在の field options を取得 ──────────────────────────────────────────────
echo "=== Status field option 取得中 ==="

field_response=$(gh api graphql -f query="
{
  node(id: \"$STATUS_FIELD_ID\") {
    ... on ProjectV2SingleSelectField {
      id
      name
      options {
        id
        name
        color
        description
      }
    }
  }
}")

# options JSON 配列を抽出
options_json=$(echo "$field_response" | python3 -c "
import sys, json
d = json.load(sys.stdin)
opts = d['data']['node']['options']
print(json.dumps(opts, ensure_ascii=False))
")

option_count=$(echo "$options_json" | python3 -c "import sys,json; print(len(json.load(sys.stdin)))")
echo "取得完了: ${option_count} option"
echo ""

# ── 目標 description マップを Python 側に渡す ────────────────────────────────
target_map=$(python3 -c "
import json
m = {
    'Backlog':      '$DESC_BACKLOG',
    'Commands':     '$DESC_COMMANDS',
    'Ready':        '$DESC_READY',
    'In progress':  '$DESC_IN_PROGRESS',
    'In review':    '$DESC_IN_REVIEW',
    'Done':         '$DESC_DONE',
    'Failed':       '$DESC_FAILED',
}
print(json.dumps(m, ensure_ascii=False))
")

# ── before/after 差分を表示 ──────────────────────────────────────────────────
echo "=== 変更差分 (before → after) ==="
echo ""

diff_result=$(python3 -c "
import sys, json

options_json = '''$options_json'''
target_map_json = '''$target_map'''
SKIP = {'Discussion', 'Tasks'}

opts = json.loads(options_json)
target = json.loads(target_map_json)

rows = []
needs_update = False

for o in opts:
    name = o['name']
    current = o.get('description') or ''
    want = target.get(name, None)

    if name in SKIP:
        rows.append({'name': name, 'current': current, 'want': '(スキップ)', 'action': '-'})
        continue

    if want is None:
        rows.append({'name': name, 'current': current, 'want': '(未定義)', 'action': '-'})
        continue

    if current == want:
        rows.append({'name': name, 'current': current, 'want': want, 'action': 'no-op'})
    else:
        rows.append({'name': name, 'current': current, 'want': want, 'action': 'update'})
        needs_update = True

print(json.dumps({'rows': rows, 'needs_update': needs_update}, ensure_ascii=False))
")

needs_update=$(echo "$diff_result" | python3 -c "import sys,json; print(json.load(sys.stdin)['needs_update'])")

echo "$diff_result" | python3 -c "
import sys, json

data = json.load(sys.stdin)

print('| Option      | Before (description) | After (description) | 変更 |')
print('|-------------|----------------------|---------------------|------|')
for r in data['rows']:
    before = (r['current'] or '(未設定)')[:60]
    if r['action'] == '-':
        print(f\"| {r['name']:<12}| {before:<52}| {r['want']:<51}| {r['action']} |\")
    elif r['action'] == 'no-op':
        print(f\"| {r['name']:<12}| (最新)                                             | -                                                 | ✓ 変更不要 |\")
    else:
        after = r['want'][:60]
        print(f\"| {r['name']:<12}| {before:<52}| {after:<51}| 🔄 更新 |\")
"

echo ""

if [[ "$needs_update" == "False" ]]; then
  echo "✓ 全 option が最新です。変更は不要です。"
  exit 0
fi

if $DRY_RUN; then
  echo "[dry-run] 上記の変更を適用するには --execute を付けてください。"
  exit 0
fi

# ── 更新用 options JSON を組み立て ───────────────────────────────────────────
echo "=== description 更新実行中 ==="

new_options_json=$(python3 -c "
import json

options_json = '''$options_json'''
target_map_json = '''$target_map'''
SKIP = {'Discussion', 'Tasks'}

opts = json.loads(options_json)
target = json.loads(target_map_json)

new_opts = []
for o in opts:
    name = o['name']
    want = target.get(name)
    if want is not None and name not in SKIP:
        desc = want
    else:
        desc = o.get('description') or ''
    new_opts.append({
        'id': o['id'],
        'name': o['name'],
        'color': o['color'],
        'description': desc,
    })

print(json.dumps(new_opts, ensure_ascii=False))
")

# GraphQL inline 用の singleSelectOptions 文字列を生成
mutation_options=$(echo "$new_options_json" | python3 -c "
import sys, json

opts = json.load(sys.stdin)
parts = []
for o in opts:
    desc = (o.get('description') or '').replace('\\\\', '\\\\\\\\').replace('\"', '\\\\\"')
    parts.append(
        '{id: \"%s\", name: \"%s\", color: %s, description: \"%s\"}' % (
            o['id'], o['name'], o['color'], desc
        )
    )
print('[' + ', '.join(parts) + ']')
")

# mutation 実行
mutation_response=$(gh api graphql -f query="
mutation {
  updateProjectV2Field(input: {
    projectId: \"$PROJECT_ID\",
    fieldId: \"$STATUS_FIELD_ID\",
    singleSelectOptions: $mutation_options
  }) {
    projectV2Field {
      ... on ProjectV2SingleSelectField {
        id
        options {
          id
          name
          description
        }
      }
    }
  }
}" 2>&1)

if echo "$mutation_response" | python3 -c "
import sys,json
d=json.load(sys.stdin)
d['data']['updateProjectV2Field']['projectV2Field']['id']
" >/dev/null 2>&1; then
  echo ""
  echo "✓ 更新成功"
  echo ""
  echo "=== After: 更新後の Status option description ==="
  echo ""
  echo "| Option | Description |"
  echo "|--------|-------------|"
  echo "$mutation_response" | python3 -c "
import sys, json
d = json.load(sys.stdin)
opts = d['data']['updateProjectV2Field']['projectV2Field']['options']
for o in opts:
    desc = o.get('description') or '(未設定)'
    print('| %-12s | %s |' % (o['name'], desc))
"
else
  echo ""
  echo "✗ 更新失敗"
  echo ""
  echo "エラー詳細:"
  echo "$mutation_response"
  echo ""
  echo "⚠ 必要な PAT スコープ:"
  echo "  - Fine-grained PAT: Organizations → Projects → Read & Write"
  echo "  - Classic PAT: 'project' スコープ"
  echo ""
  echo "現在の GH_TOKEN で上記権限がない場合は、適切な権限を持つトークンを設定してから再実行してください。"
  exit 1
fi

exit 0
