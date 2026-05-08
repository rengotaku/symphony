#!/bin/zsh
# Stop hook: check CI status for the current PR before allowing Claude to stop.
#
# Decision logic:
#   CI pending  → block, ask Claude to wait (retry count +1)
#   CI failing  → block, require root-cause fix with prohibition clause (retry count +1)
#   CI success / no PR / no checks → allow stop (exit 0)
#   retry count >= MAX_ATTEMPTS → convert PR to draft, post warning, allow stop
#
# State: $SYMPHONY_STOP_ATTEMPTS_FILE holds the attempt count (integer).
# Runner initialises it to "0" at run start and rw-binds it into the sandbox.

set +e

MAX_ATTEMPTS=${SYMPHONY_STOP_MAX_ATTEMPTS:-3}
[[ "$MAX_ATTEMPTS" =~ ^[0-9]+$ ]] || MAX_ATTEMPTS=3

# --- read retry counter ---
attempts=0
if [[ -n "${SYMPHONY_STOP_ATTEMPTS_FILE:-}" && -f "$SYMPHONY_STOP_ATTEMPTS_FILE" ]]; then
    raw=$(< "$SYMPHONY_STOP_ATTEMPTS_FILE" 2>/dev/null)
    [[ "$raw" =~ ^[0-9]+$ ]] && attempts=$raw
fi

# --- identify repo and branch ---
REPO=$(git remote get-url origin 2>/dev/null | \
    sed -E 's|.*github\.com[:/]([^/]+/[^/]+)(\.git)?$|\1|')
BRANCH=$(git rev-parse --abbrev-ref HEAD 2>/dev/null)

if [[ -z "$REPO" || -z "$BRANCH" || "$BRANCH" == "HEAD" ]]; then
    exit 0
fi

# --- find open PR for this branch ---
PR_NUM=$(gh pr list --repo "$REPO" --head "$BRANCH" \
    --state open --json number --jq '.[0].number' 2>/dev/null)
if [[ -z "$PR_NUM" || "$PR_NUM" == "null" ]]; then
    exit 0
fi

# --- check CI via gh pr checks ---
# gh pr checks --json returns uppercase GraphQL enum values for state/conclusion:
#   state:      COMPLETED | IN_PROGRESS | QUEUED | WAITING | PENDING | REQUESTED
#   conclusion: SUCCESS | FAILURE | NEUTRAL | CANCELLED | TIMED_OUT | STARTUP_FAILURE | SKIPPED | ACTION_REQUIRED
CI_JSON=$(gh pr checks "$PR_NUM" --repo "$REPO" \
    --json name,state,conclusion 2>/dev/null || echo "[]")

if [[ "$CI_JSON" == "[]" || "$CI_JSON" == "null" ]]; then
    exit 0
fi

HAS_PENDING=$(printf '%s' "$CI_JSON" | \
    jq 'any(.[]; .state != "COMPLETED")' 2>/dev/null || echo "false")
HAS_FAILURE=$(printf '%s' "$CI_JSON" | \
    jq 'any(.[]; .state == "COMPLETED" and
        (.conclusion == "FAILURE" or .conclusion == "TIMED_OUT" or .conclusion == "STARTUP_FAILURE"))' \
    2>/dev/null || echo "false")

# All checks completed without hard failures → allow stop
if [[ "$HAS_PENDING" != "true" && "$HAS_FAILURE" != "true" ]]; then
    exit 0
fi

# --- exceeded retry threshold: convert to draft and allow stop ---
if [[ $attempts -ge $MAX_ATTEMPTS ]]; then
    PR_NODE_ID=$(gh api "repos/$REPO/pulls/$PR_NUM" --jq '.node_id' 2>/dev/null || echo "")
    if [[ -n "$PR_NODE_ID" ]]; then
        gh api graphql \
            -f query='mutation($id: ID!) { convertPullRequestToDraft(input: {pullRequestId: $id}) { pullRequest { isDraft } } }' \
            -f id="$PR_NODE_ID" \
            2>/dev/null || true
    fi
    gh pr comment "$PR_NUM" --repo "$REPO" \
        --body "⚠️ **Symphony Stop hook**: CI still not green after $((attempts + 1)) checks. Converted PR to draft — please investigate CI failures manually." \
        2>/dev/null || true
    exit 0
fi

# --- increment attempt counter ---
new_attempts=$((attempts + 1))
if [[ -n "${SYMPHONY_STOP_ATTEMPTS_FILE:-}" ]]; then
    printf '%d' "$new_attempts" > "$SYMPHONY_STOP_ATTEMPTS_FILE" 2>/dev/null || true
fi

remaining=$((MAX_ATTEMPTS - new_attempts))

# --- pending: ask Claude to wait ---
if [[ "$HAS_PENDING" == "true" ]]; then
    jq -n \
        --arg pr "$PR_NUM" \
        --argjson rem "$remaining" \
        '{"decision":"block","reason":
            ("CI is still pending on PR #" + $pr + ". " +
             "Please wait for CI to complete before stopping " +
             "(e.g. run: gh pr checks " + $pr + " --watch). " +
             "Remaining stop attempts before draft conversion: " + ($rem | tostring) + ".")}'
    exit 2
fi

# --- failure: require root-cause fix ---
CI_TEXT=$(gh pr checks "$PR_NUM" --repo "$REPO" 2>&1 || echo "(unable to fetch CI details)")
jq -n \
    --arg pr "$PR_NUM" \
    --arg ci "$CI_TEXT" \
    --argjson rem "$remaining" \
    '{"decision":"block","reason":
        ("CI failing on PR #" + $pr + ":\n\n```\n" + $ci + "\n```\n\n" +
         "You MUST fix the root cause. You MAY NOT:\n" +
         "- Skip / disable / .skip / xit tests\n" +
         "- Weaken assertions or remove test cases\n" +
         "- Add eslint-disable for new violations\n" +
         "- Set CI to ignore failing checks\n\n" +
         "If you cannot fix within " + ($rem | tostring) + " more attempt(s), " +
         "post a comment explaining the failure and convert the PR to draft. " +
         "Do not silence the failure.")}'
exit 2
