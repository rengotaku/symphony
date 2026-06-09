#!/bin/zsh
# retag-status.sh — Projects v2 の Discussion / Tasks → Backlog retag スクリプト
#
# 用途: 既存 project item の Status が "Discussion" または "Tasks" のものを
#       "Backlog" に一括変更する（Issue #715 / Parent #706 の前提作業）。
#
# 実行要件:
#   - GH_TOKEN に "project" スコープを持つ PAT または classic token が必要
#     (Fine-grained PAT の場合は「Repository and organization permissions」>
#      「Projects」を Read & Write に設定)
#   - gh CLI (https://cli.github.com/) がインストール済みであること
#
# 使い方:
#   # 変更対象の一覧表示のみ（dry-run, デフォルト）
#   ./scripts/projects/retag-status.sh
#
#   # 実際に retag を実行
#   ./scripts/projects/retag-status.sh --execute
#
# idempotent: 既に Backlog な item は変更せず、2 回実行しても差分は出ない。

set -euo pipefail

# ── 定数 (internal/config/config.go と同期) ─────────────────────────────────
readonly PROJECT_ID="PVT_kwHOADGAFs4BWfYu"
readonly STATUS_FIELD_ID="PVTSSF_lAHOADGAFs4BWfYuzhRzN14"
readonly STATUS_BACKLOG="132beccd"
readonly STATUS_DISCUSSION="4cc7ec45"
readonly STATUS_TASKS="ecacfb03"

# ── 引数解析 ────────────────────────────────────────────────────────────────
DRY_RUN=true
for arg in "$@"; do
  if [[ "$arg" == "--execute" ]]; then
    DRY_RUN=false
  fi
done

if $DRY_RUN; then
  echo "[dry-run] 変更対象の列挙のみ実行します。実際に変更するには --execute を付けてください。"
else
  echo "[execute] 対象 item を Backlog に retag します。"
fi

# ── プロジェクト item を全件取得 ─────────────────────────────────────────────
echo ""
echo "=== Projects v2 Status 分布スナップショット (before) ==="

fetch_items() {
  local after_cursor="${1:-}"
  local cursor_arg=""
  if [[ -n "$after_cursor" ]]; then
    cursor_arg=", after: \"$after_cursor\""
  fi

  gh api graphql -f query="
  {
    node(id: \"$PROJECT_ID\") {
      ... on ProjectV2 {
        items(first: 100${cursor_arg}) {
          pageInfo {
            hasNextPage
            endCursor
          }
          nodes {
            id
            fieldValues(first: 20) {
              nodes {
                ... on ProjectV2ItemFieldSingleSelectValue {
                  optionId
                  name
                  field {
                    ... on ProjectV2SingleSelectField {
                      id
                    }
                  }
                }
              }
            }
            content {
              ... on Issue {
                number
                title
                state
              }
            }
          }
        }
      }
    }
  }"
}

# 全ページ取得してステータス別に分類
declare -A status_counts
status_counts["Discussion"]=0
status_counts["Tasks"]=0
status_counts["Backlog"]=0
status_counts["Other"]=0

declare -a target_items=()  # retag 対象 (item_id:issue_number:issue_title:current_status)

has_next=true
cursor=""

while $has_next; do
  response=$(fetch_items "$cursor")

  # ページネーション情報
  has_next_raw=$(echo "$response" | python3 -c "import sys,json; d=json.load(sys.stdin); print(d['data']['node']['items']['pageInfo']['hasNextPage'])" 2>/dev/null || echo "false")
  cursor=$(echo "$response" | python3 -c "import sys,json; d=json.load(sys.stdin); print(d['data']['node']['items']['pageInfo']['endCursor'] or '')" 2>/dev/null || echo "")
  has_next=$([[ "$has_next_raw" == "True" || "$has_next_raw" == "true" ]] && echo true || echo false)

  # 各 item を処理
  while IFS= read -r item_json; do
    item_id=$(echo "$item_json" | python3 -c "import sys,json; print(json.load(sys.stdin)['id'])" 2>/dev/null || continue)
    issue_number=$(echo "$item_json" | python3 -c "
import sys,json
d = json.load(sys.stdin)
c = d.get('content') or {}
print(c.get('number', '?'))
" 2>/dev/null || echo "?")
    issue_title=$(echo "$item_json" | python3 -c "
import sys,json
d = json.load(sys.stdin)
c = d.get('content') or {}
print(c.get('title', '(no title)')[:60])
" 2>/dev/null || echo "(no title)")
    issue_state=$(echo "$item_json" | python3 -c "
import sys,json
d = json.load(sys.stdin)
c = d.get('content') or {}
print(c.get('state', '?'))
" 2>/dev/null || echo "?")

    # Status フィールド値を取得
    option_id=$(echo "$item_json" | python3 -c "
import sys,json
d = json.load(sys.stdin)
for fv in d.get('fieldValues', {}).get('nodes', []):
    if fv and fv.get('field', {}).get('id') == '$STATUS_FIELD_ID':
        print(fv.get('optionId', ''))
        sys.exit(0)
print('')
" 2>/dev/null || echo "")
    status_name=$(echo "$item_json" | python3 -c "
import sys,json
d = json.load(sys.stdin)
for fv in d.get('fieldValues', {}).get('nodes', []):
    if fv and fv.get('field', {}).get('id') == '$STATUS_FIELD_ID':
        print(fv.get('name', ''))
        sys.exit(0)
print('(no status)')
" 2>/dev/null || echo "(no status)")

    # 集計
    case "$option_id" in
      "$STATUS_DISCUSSION")
        status_counts["Discussion"]=$((status_counts["Discussion"] + 1))
        # OPEN issue のみ retag 対象 (Done/Failed 状態の issue は除外)
        if [[ "$issue_state" == "OPEN" ]]; then
          target_items+=("${item_id}:${issue_number}:${issue_title}:Discussion")
        fi
        ;;
      "$STATUS_TASKS")
        status_counts["Tasks"]=$((status_counts["Tasks"] + 1))
        if [[ "$issue_state" == "OPEN" ]]; then
          target_items+=("${item_id}:${issue_number}:${issue_title}:Tasks")
        fi
        ;;
      "$STATUS_BACKLOG")
        status_counts["Backlog"]=$((status_counts["Backlog"] + 1))
        ;;
      *)
        status_counts["Other"]=$((status_counts["Other"] + 1))
        ;;
    esac
  done < <(echo "$response" | python3 -c "
import sys,json
d = json.load(sys.stdin)
for node in d['data']['node']['items']['nodes']:
    if node:
        print(json.dumps(node))
" 2>/dev/null)
done

# ── Before スナップショット表示 ────────────────────────────────────────────
echo ""
echo "| Status      | 件数 |"
echo "|-------------|------|"
echo "| Discussion  | ${status_counts[Discussion]} |"
echo "| Tasks       | ${status_counts[Tasks]} |"
echo "| Backlog     | ${status_counts[Backlog]} |"
echo "| Other/No Status | ${status_counts[Other]} |"
echo ""
echo "retag 対象 (OPEN issue の Discussion + Tasks): ${#target_items[@]} 件"

if [[ ${#target_items[@]} -eq 0 ]]; then
  echo ""
  echo "retag 対象が 0 件です。既に完了済みか、対象 item が存在しません。"
  exit 0
fi

echo ""
echo "--- retag 対象一覧 ---"
for entry in "${target_items[@]}"; do
  item_id="${entry%%:*}"
  rest="${entry#*:}"
  issue_number="${rest%%:*}"
  rest="${rest#*:}"
  issue_title="${rest%%:*}"
  current_status="${rest##*:}"
  echo "  #${issue_number} [${current_status}] ${issue_title} (item: ${item_id})"
done

if $DRY_RUN; then
  echo ""
  echo "[dry-run] 上記 ${#target_items[@]} 件を Backlog に変更します（実行には --execute を付けてください）"
  exit 0
fi

# ── 実際の retag 実行 ────────────────────────────────────────────────────────
echo ""
echo "=== retag 実行中 ==="

success=0
fail=0

for entry in "${target_items[@]}"; do
  item_id="${entry%%:*}"
  rest="${entry#*:}"
  issue_number="${rest%%:*}"
  rest="${rest#*:}"
  issue_title="${rest%%:*}"
  current_status="${rest##*:}"

  printf "  #%s [%s → Backlog] %s ... " "$issue_number" "$current_status" "$issue_title"

  result=$(gh api graphql -f query="
  mutation {
    updateProjectV2ItemFieldValue(input: {
      projectId: \"$PROJECT_ID\",
      itemId: \"$item_id\",
      fieldId: \"$STATUS_FIELD_ID\",
      value: { singleSelectOptionId: \"$STATUS_BACKLOG\" }
    }) {
      projectV2Item {
        id
      }
    }
  }" 2>&1)

  if echo "$result" | python3 -c "import sys,json; d=json.load(sys.stdin); d['data']['updateProjectV2ItemFieldValue']['projectV2Item']['id']" >/dev/null 2>&1; then
    echo "OK"
    success=$((success + 1))
  else
    echo "FAILED"
    echo "    エラー: $result"
    fail=$((fail + 1))
  fi
done

echo ""
echo "=== retag 完了: 成功 $success 件 / 失敗 $fail 件 ==="

# ── After スナップショット ────────────────────────────────────────────────────
if [[ $success -gt 0 ]]; then
  echo ""
  echo "=== 検証: Discussion / Tasks 残件確認 (after) ==="

  remaining_disc=0
  remaining_tasks=0
  after_cursor=""
  after_has_next=true

  while $after_has_next; do
    after_response=$(fetch_items "$after_cursor")
    after_has_next_raw=$(echo "$after_response" | python3 -c "import sys,json; d=json.load(sys.stdin); print(d['data']['node']['items']['pageInfo']['hasNextPage'])" 2>/dev/null || echo "false")
    after_cursor=$(echo "$after_response" | python3 -c "import sys,json; d=json.load(sys.stdin); print(d['data']['node']['items']['pageInfo']['endCursor'] or '')" 2>/dev/null || echo "")
    after_has_next=$([[ "$after_has_next_raw" == "True" || "$after_has_next_raw" == "true" ]] && echo true || echo false)

    counts=$(echo "$after_response" | python3 -c "
import sys,json
disc=0; tasks=0
d=json.load(sys.stdin)
for node in d['data']['node']['items']['nodes']:
    if not node: continue
    for fv in node.get('fieldValues',{}).get('nodes',[]):
        if not fv: continue
        if fv.get('field',{}).get('id') == '$STATUS_FIELD_ID':
            oid = fv.get('optionId','')
            if oid == '$STATUS_DISCUSSION': disc+=1
            elif oid == '$STATUS_TASKS': tasks+=1
print(disc, tasks)
" 2>/dev/null || echo "0 0")
    remaining_disc=$((remaining_disc + ${counts%% *}))
    remaining_tasks=$((remaining_tasks + ${counts##* }))
  done

  echo ""
  echo "| Status     | 残件 |"
  echo "|------------|------|"
  echo "| Discussion | $remaining_disc |"
  echo "| Tasks      | $remaining_tasks |"
  echo ""

  if [[ $remaining_disc -eq 0 && $remaining_tasks -eq 0 ]]; then
    echo "✓ Discussion / Tasks 件数 = 0 件。retag 完了を確認。"
  else
    echo "⚠ 残件あり。手動確認が必要です。"
    exit 1
  fi
fi

exit $fail
