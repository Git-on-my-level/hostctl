#!/bin/sh
# Build the disposable fixture behind docs/comparison/example-census.recipe.json.
#
# It writes a synthetic machine id, a small directory tree and a one-class
# storage prescription at fixed role paths under /srv/example, so the worked
# example records the same bundle shape on any machine without naming one.
# `make example-bundle` runs it inside a throwaway Linux container. It refuses
# to run anywhere else, because it writes /etc/machine-id.
set -eu

machine_id=0123456789abcdef0123456789abcdef
root=/srv/example

if [ ! -f /.dockerenv ] && [ ! -f /run/.containerenv ]; then
  echo "example-census-fixture: refusing to run outside a disposable container" >&2
  exit 2
fi
if [ -e "$root" ]; then
  echo "example-census-fixture: $root already exists; start from a fresh container" >&2
  exit 2
fi
if [ -s /etc/machine-id ] && [ "$(cat /etc/machine-id)" != "$machine_id" ]; then
  echo "example-census-fixture: /etc/machine-id is already set to another id" >&2
  exit 2
fi
printf '%s\n' "$machine_id" > /etc/machine-id

# The tree census walks: two counted entries under kept/, plus one entry named
# excluded that the class prescription and the authority both prune.
mkdir -p "$root/tree/kept" "$root/tree/excluded"
printf 'payload\n' > "$root/tree/kept/leaf"
printf 'pruned\n' > "$root/tree/excluded/leaf"

reviewed_at=$(date -u -d '-1 hour' +%Y-%m-%dT%H:%M:%SZ)
valid_until=$(date -u -d '+1 day' +%Y-%m-%dT%H:%M:%SZ)
mkdir -p "$root/config/storage"
cat > "$root/config/storage/ephemeral.yaml" <<EOF
{"schema_version":"2.0","host_id":"linux:$machine_id","reviewed_at":"$reviewed_at","valid_until":"$valid_until",
 "headroom":{"warn_free_gib":0,"critical_free_gib":0,"protected_reserve_gib":0,"growth_warn_gib_per_hour":0},
 "plans":{"max_age_minutes":30},"automatic":{"max_items":1,"max_bytes_gib":1},
 "classes":{"example-census":{"eligibility":"review","handler":"bounded_tree",
  "handler_parameters":{"discovery":{"mode":"bounded"},"sub_actions":[]},
  "roots":[{"path":"$root/tree","max_depth":5,"all_children":true,"exclude_names":["excluded"]}],
  "name_globs":[],"protect_markers":[],"disposable_markers":[],"sentinels":{},"require_sentinels":[],
  "age":{"source":"self","min_age_hours":0,"exclude_globs":[]},"exact_pins":[],
  "coverage":{"min_discovered_items":0,"allow_no_matches":{"reason":"worked example: census only, nothing is reclaimed","expires_at":"$valid_until"}},
  "description":"worked comparison example"}}}
EOF
git -C "$root/config" -c init.defaultBranch=main init -q
git -C "$root/config" add .
git -C "$root/config" -c user.name=example -c user.email=example@example.invalid commit -qm "example prescription"
