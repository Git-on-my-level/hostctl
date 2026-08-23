#!/bin/sh
# VM-only storage apply + reversal rehearsal. Never touches the laptop's macctl.
set -eu

H="${HOSTCTL:-$HOME/.local/bin/hostctl}"
ROOT="${REHEARSAL_ROOT:-$HOME/hc-rehearsal}"
CFG="${REHEARSAL_CFG:-$HOME/hc-rehearsal-cfg}"
CLASS=labelled-trash

die() { echo "rehearsal: $*" >&2; exit 1; }

command -v "$H" >/dev/null 2>&1 || die "hostctl not found at $H"
"$H" version >/dev/null 2>&1 || "$H" --version >/dev/null 2>&1 || true

# Refuse if this looks like a live Host B home with macctl acting.
if [ -x "$HOME/.local/bin/macctl" ] && [ "$(uname -s)" = "Darwin" ]; then
  die "refusing to run on a Darwin host that has macctl; this rehearsal is guest-only"
fi

rm -rf "$ROOT" "$CFG"
mkdir -p "$ROOT/drop-apc-trashed" "$CFG/storage"
printf 'fixture\n' > "$ROOT/drop-apc-trashed/payload"
printf 'fixture\n' > "$ROOT/drop-apc-trashed/one"
printf 'fixture\n' > "$ROOT/drop-apc-trashed/two"

HOST_ID="$("$H" context | python3 -c 'import json,sys; e=json.load(sys.stdin); print((e.get("host") or {}).get("id") or "")')"
[ -n "$HOST_ID" ] || die "could not read host id from context"

python3 - "$CFG" "$ROOT" "$HOST_ID" <<'PY'
import json, pathlib, sys
cfg, root, host = pathlib.Path(sys.argv[1]), sys.argv[2], sys.argv[3]
doc = {
  "schema_version": "2.3",
  "host_id": host,
  "reviewed_at": "2026-08-22T00:00:00Z",
  "valid_until": "2027-08-22T00:00:00Z",
  "headroom": {"warn_free_gib": 1, "critical_free_gib": 0.5, "protected_reserve_gib": 0, "growth_warn_gib_per_hour": 8},
  "plans": {"max_age_minutes": 30},
  "automatic": {"max_items": 50, "max_bytes_gib": 1},
  "classes": {
    "labelled-trash": {
      "eligibility": "auto",
      "handler": "bounded_tree",
      "handler_parameters": {"discovery": {"mode": "bounded"}, "sub_actions": []},
      "roots": [{"path": root, "max_depth": 1, "all_children": True, "exclude_names": []}],
      "name_globs": ["*-apc-trashed"],
      "protect_markers": [],
      "disposable_markers": [],
      "sentinels": {},
      "require_sentinels": [],
      "age": {"source": "self", "min_age_hours": 0},
      "exact_pins": [],
      "coverage": {"min_discovered_items": 0, "allow_no_matches": {"reason": "rehearsal", "expires_at": "2027-08-22T00:00:00Z"}},
      "description": "VM rehearsal disposable labelled trash"
    }
  }
}
(cfg / "storage" / "ephemeral.json").write_text(json.dumps(doc, indent=2) + "\n")
print("prescription written for", host)
PY

PLAN_DIR="${TMPDIR:-/tmp}/hc-rehearsal-plan"
mkdir -p "$PLAN_DIR"
echo "=== RECORD incumbent candidate set ==="
"$H" --config "$CFG" storage plan --class "$CLASS" > "$PLAN_DIR/envelope.json"
python3 - "$PLAN_DIR/envelope.json" "$PLAN_DIR/plan.json" <<'PY'
import json, pathlib, sys
env = json.loads(pathlib.Path(sys.argv[1]).read_text())
if not env.get("ok"):
    raise SystemExit("plan failed: " + json.dumps(env.get("errors"), indent=2))
pathlib.Path(sys.argv[2]).write_text(json.dumps(env["result"], indent=2) + "\n")
print("plan digest", (env["result"] or {}).get("digest"))
print("actions", len((env["result"] or {}).get("actions") or []))
PY

echo "=== FORWARD apply ==="
set +e
"$H" --config "$CFG" storage apply --plan "$PLAN_DIR/plan.json"
APPLY_EXIT=$?
set -e
echo "APPLY_EXIT=$APPLY_EXIT"
if [ -e "$ROOT/drop-apc-trashed" ]; then
  die "target still present after apply"
fi
echo "TARGET_GONE"

echo "=== REPLAY dry-run ==="
set +e
"$H" --config "$CFG" storage apply --plan "$PLAN_DIR/plan.json" --dry-run > "$PLAN_DIR/replay.json"
REPLAY_EXIT=$?
set -e
echo "REPLAY_EXIT=$REPLAY_EXIT"
python3 - "$PLAN_DIR/replay.json" <<'PY'
import json, pathlib, sys
env = json.loads(pathlib.Path(sys.argv[1]).read_text())
result = env.get("result") or {}
actions = result.get("actions") or []
states = [a.get("result") or a.get("decision") for a in actions]
print("replay_states", states)
summary = result.get("summary") or {}
print("replay_summary", summary)
if not actions:
    raise SystemExit("replay had no actions")
if not all(s == "already_absent" for s in states):
    raise SystemExit("replay was not already_absent: " + str(states))
print("REPLAY_ALREADY_ABSENT")
PY

echo "=== REVERSE: restore fixture, do not schedule auto ==="
mkdir -p "$ROOT/drop-apc-trashed"
printf 'restored\n' > "$ROOT/drop-apc-trashed/payload"
if [ -e /etc/systemd/system/hostctl-storage-auto.service ] || [ -e /Library/LaunchDaemons/ai.hostctl.storage-auto.plist ]; then
  die "hostctl auto unit is present; rehearsal must not schedule auto"
fi
echo "NO_AUTO_UNIT"
echo "RESTORED"
echo "REHEARSAL_OK"
