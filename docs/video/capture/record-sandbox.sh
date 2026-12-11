#!/bin/sh
# Rebuilds the throwaway host the video's terminal and verdicts come from, and
# records each command's JSON envelope. Nothing outside DEMO is touched.
# Usage: capture/record-sandbox.sh DEMO_DIR HOSTCTL_BINARY [REPO_CHECKOUT]
set -eu
S=$1; BIN=$2; REPO=${3:-$(cd "$(dirname "$0")/../../.." && pwd)}
rm -rf "$S"; mkdir -p "$S/home/code" "$S/remotes" "$S/outputs"
export HOME="$S/home"; O="$S/outputs"; C="$HOME/.config/hostctl"; mkdir -p "$C"
G() { git -c user.name=you -c user.email=you@example.com "$@"; }
G init -q --bare "$S/remotes/api.git"
G init -q -b main "$HOME/code/api"; cd "$HOME/code/api"
echo "# api" > README.md; printf 'node_modules/\ndist/\n' > .gitignore; G add .; G commit -qm init
G remote add origin "$S/remotes/api.git"; G push -q origin main
mk() { G worktree add -q -b "$1" "$HOME/code/wt/$1" main && cd "$HOME/code/wt/$1"; }
fill() { mkdir -p "$1"; head -c "$2" /dev/zero > "$1/blob.bin"; }
mk agent-fix-login;       echo a > login.ts;   G add .; G commit -qm fix;   G push -q origin agent-fix-login;    fill node_modules/react 300000000; fill dist 50000000
mk agent-search-index;    echo s > search.ts;  G add .; G commit -qm s;     G push -q origin agent-search-index; fill node_modules/x 800000000
mk agent-billing-retry;   echo b > billing.ts; G add .; G commit -qm wip;   fill node_modules/y 400000000   # never pushed
mk agent-onboarding-copy; echo d > draft.md;   fill node_modules/z 200000000                                 # untracked file
mk agent-perf-trace;      echo p > perf.ts;    G add .; G commit -qm perf;  G push -q origin agent-perf-trace;   fill node_modules/w 600000000
mk release-notes;         echo r > notes.md;   G add .; G commit -qm notes; G push -q origin release-notes; touch DISK_SPACE_KEEP; fill node_modules/v 100000000
find "$HOME/code" -exec touch -h -t 202611200900 {} +          # older than the 14-day gate
(cd "$REPO" && scripts/install.sh --binary "$BIN" --prefix "$HOME/.local" >/dev/null)
H="$HOME/.local/bin/hostctl"
(cd "$HOME/code/wt/agent-perf-trace" && exec sleep 600) & HOLDER=$!      # an agent still working here
trap 'kill $HOLDER 2>/dev/null || true' EXIT
"$H" storage init --config "$C" --root "$HOME/code" > "$O/init.json"
"$H" storage publish-claims --config "$C" > "$O/claims.json"
"$H" storage inventory --matched-set --config "$C" > "$O/inventory-m.json"
"$H" storage review --class linked-worktrees --config "$C" > "$O/review-wt.json"
jq '.result.acknowledgement | .acknowledged_by = "you" | .candidates |= map(.acknowledged = true)' "$O/review-wt.json" > "$O/sheet.json"
"$H" storage plan --class linked-worktrees --acknowledgement "$O/sheet.json" --config "$C" | jq .result > "$O/plan.json"
"$H" storage apply --plan "$O/plan.json" --dry-run --config "$C" > "$O/apply-dry.json"
"$H" storage apply --plan "$O/plan.json" --config "$C" > "$O/apply.json"
jq -c '.result.matched_set.classes[] | select(.name == "linked-worktrees") | .retained[] | {dir: (.path | split("/") | last), reason}' "$O/inventory-m.json"
jq -c '.result.actions[] | select(.result == "applied") | {dir: (.path | split("/") | last), reason}' "$O/apply.json"
jq -c '.result.summary | {applied, failed, measured_reclaimed_bytes}' "$O/apply.json"
