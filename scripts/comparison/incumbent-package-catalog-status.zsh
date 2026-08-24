#!/bin/zsh
set -eu
setopt extendedglob

[[ $# -eq 2 && -r "$1" && -x "$2" ]] || {
  print -u2 "usage: incumbent-package-catalog-status.zsh /absolute/path/to/Brewfile /absolute/path/to/brew"
  exit 2
}
command -v jq >/dev/null 2>&1 || { print -u2 "jq is required"; exit 2; }

brewfile="$1"
brew="$2"

declarations="$({
  typeset -A seen
  typeset line declaration name kind
  while IFS= read -r line; do
    [[ -n "$line" ]] || continue
    if [[ "$line" == 'brew "'*'"' ]]; then
      declaration=brew
      kind=formula
    elif [[ "$line" == 'cask "'*'"' ]]; then
      declaration=cask
      kind=cask
    else
      print -u2 "Brewfile contains an unsupported declaration"
      exit 2
    fi
    name="${line#${declaration} \"}"
    name="${name%\"}"
    [[ "$name" == [A-Za-z0-9._+-]## && -z "${seen[$name]-}" ]] || {
      print -u2 "Brewfile contains an unsafe or duplicate package name"
      exit 2
    }
    seen[$name]=1
    printf '%s\t%s\n' "$name" "$kind"
  done < "$brewfile"
} | jq -Rsc 'split("\n") | map(select(length > 0) | split("\t") | {name: .[0], kind: .[1]}) | sort_by(.name)')"

formula_versions="$("$brew" list --formula --versions | jq -Rsc '
  split("\n") | map(select(length > 0) | split(" ") |
  {key: ("formula:" + .[0]), value: (.[1:] | sort)}) | from_entries')"
cask_versions="$("$brew" list --cask --versions | jq -Rsc '
  split("\n") | map(select(length > 0) | split(" ") |
  {key: ("cask:" + .[0]), value: (.[1:] | sort)}) | from_entries')"
versions="$(jq -cn --argjson formula "$formula_versions" --argjson cask "$cask_versions" '$formula * $cask')"

formula_outdated="$("$brew" outdated --formula --json=v2)"
cask_outdated="$("$brew" outdated --cask --json=v2)"
outdated="$(jq -cn --argjson formula "$formula_outdated" --argjson cask "$cask_outdated" '
  ([ $formula.formulae[].name | "formula:" + . ] +
   [ $cask.casks[].token | "cask:" + . ]) |
  map({key: ., value: true}) | from_entries')"

jq -cn \
  --argjson declarations "$declarations" \
  --argjson versions "$versions" \
  --argjson outdated "$outdated" '
  [$declarations[] |
    (.kind + ":" + .name) as $key |
    ($versions[$key] != null) as $installed |
    {
      name: .name,
      authority_name: .name,
      authority_kind: .kind,
      expect: "catalog_current",
      state: (if $installed then "present" else "absent" end),
      catalog_state: (if ($installed | not) then "not_requested" elif $outdated[$key] then "outdated" else "current" end),
      observed_versions: ($versions[$key] // [])
    }
  ] as $references |
  {
    references: $references,
    counts: {
      total: ($references | length),
      present: ([$references[] | select(.state == "present")] | length),
      absent: ([$references[] | select(.state == "absent")] | length),
      current: ([$references[] | select(.catalog_state == "current")] | length),
      outdated: ([$references[] | select(.catalog_state == "outdated")] | length),
      not_requested: ([$references[] | select(.catalog_state == "not_requested")] | length)
    }
  }'
