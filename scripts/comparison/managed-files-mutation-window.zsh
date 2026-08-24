#!/bin/zsh
set -eu

[[ $# -eq 4 && -x "$1" && -d "$2" && "$3" == /* && "$4" == /* ]] || {
  print -u2 "usage: managed-files-mutation-window.zsh HOSTCTL CONFIG_DIR STATE_DIR TARGET"
  exit 2
}

binary="$1"
config="$2"
state_dir="$3"
target="$4"
summary="$state_dir/summary.json"
plan_envelope="$state_dir/plan-envelope.json"
plan="$state_dir/plan.json"

if [[ -f "$summary" ]]; then
  /usr/bin/jq -ce . "$summary"
  exit 0
fi

[[ ! -e "$target" && ! -L "$target" ]] || {
  print -u2 "mutation rehearsal target is not initially absent: $target"
  exit 2
}
mkdir -p "${target:h}" "$state_dir"
chmod 0700 "${target:h}" "$state_dir"

"$binary" --config "$config" managed-files plan > "$plan_envelope"
/usr/bin/jq -e '.ok == true and (.result.actions | length) == 1 and .result.actions[0].name == "zz-mutation-rehearsal" and .result.actions[0].prior_target.state == "absent"' "$plan_envelope" >/dev/null
/usr/bin/jq '.result' "$plan_envelope" > "$plan.new"
chmod 0600 "$plan.new"
mv "$plan.new" "$plan"

dry="$state_dir/dry-run.json"
first="$state_dir/first-forward.json"
reverse="$state_dir/reverse.json"
second="$state_dir/second-forward.json"
cleanup="$state_dir/cleanup-reverse.json"

"$binary" --config "$config" managed-files apply --plan "$plan" --dry-run > "$dry"
/usr/bin/jq -e '.ok == true and .result.dry_run == true and .result.mutated == false and .result.actions[0].result == "would_apply"' "$dry" >/dev/null

"$binary" --config "$config" managed-files apply --plan "$plan" > "$first"
/usr/bin/jq -e '.ok == true and .result.mutated == true and .result.actions[0].result == "applied"' "$first" >/dev/null
[[ "$(/usr/bin/readlink "$target")" == "$(/usr/bin/jq -r '.actions[0].desired_link_text' "$plan")" ]]

"$binary" --config "$config" managed-files reverse --plan "$plan" > "$reverse"
/usr/bin/jq -e '.ok == true and .result.mutated == true and .result.actions[0].result == "reversed"' "$reverse" >/dev/null
[[ ! -e "$target" && ! -L "$target" ]]

"$binary" --config "$config" managed-files apply --plan "$plan" > "$second"
/usr/bin/jq -e '.ok == true and .result.mutated == true and .result.actions[0].result == "applied"' "$second" >/dev/null
[[ "$(/usr/bin/readlink "$target")" == "$(/usr/bin/jq -r '.actions[0].desired_link_text' "$plan")" ]]

"$binary" --config "$config" managed-files reverse --plan "$plan" > "$cleanup"
/usr/bin/jq -e '.ok == true and .result.mutated == true and .result.actions[0].result == "reversed"' "$cleanup" >/dev/null
[[ ! -e "$target" && ! -L "$target" ]]

/usr/bin/jq -cn \
  --arg plan_digest "$(/usr/bin/jq -r '.digest' "$plan")" \
  '{schema_version:"1.0",plan_digest:$plan_digest,dry_run:"would_apply",first_forward:"applied",first_reverse:"reversed",second_forward:"applied",cleanup_reverse:"reversed",final_state:"absent",secret_values_observed:0}' > "$summary.new"
chmod 0600 "$summary.new"
mv "$summary.new" "$summary"
/usr/bin/jq -ce . "$summary"
