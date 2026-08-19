package config

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"hostctl/internal/contract"
)

func TestConfigSourceStatesAndAllowedFields(t *testing.T) {
	now := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	live := "darwin:LIVE"
	tests := []struct {
		name, state string
		prepare     func(*testing.T, string) string
	}{
		{"ready", "ready", func(t *testing.T, root string) string {
			writeConfig(t, root, configJSON(live, now.Add(-time.Hour), now.Add(time.Hour), ""))
			initGit(t, root)
			return root
		}},
		{"absent", "absent", func(t *testing.T, root string) string { return filepath.Join(root, "missing") }},
		{"malformed", "malformed", func(t *testing.T, root string) string {
			writeConfig(t, root, configJSON(live, now.Add(-time.Hour), now.Add(time.Hour), `,"unknown":true`))
			return root
		}},
		{"host_mismatch", "host_mismatch", func(t *testing.T, root string) string {
			writeConfig(t, root, configJSON("darwin:OTHER", now.Add(-time.Hour), now.Add(time.Hour), ""))
			initGit(t, root)
			return root
		}},
		{"dirty", "dirty", func(t *testing.T, root string) string {
			writeConfig(t, root, configJSON(live, now.Add(-time.Hour), now.Add(time.Hour), ""))
			initGit(t, root)
			if err := os.WriteFile(filepath.Join(root, "dirty"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			return root
		}},
		{"stale", "stale", func(t *testing.T, root string) string {
			writeConfig(t, root, configJSON(live, now.Add(-2*time.Hour), now.Add(-time.Hour), ""))
			initGit(t, root)
			return root
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			path := test.prepare(t, root)
			before := snapshot(t, root)
			source := Resolve(path, &live, now)
			if source.Identity.State != test.state {
				t.Fatalf("state=%s want=%s", source.Identity.State, test.state)
			}
			if after := snapshot(t, root); before != after {
				t.Fatalf("config probe mutated source\nbefore=%s\nafter=%s", before, after)
			}
			assertAllowedFields(t, source.Identity, test.state)
		})
	}
}

func TestYAMLConfigAndDuplicateKeys(t *testing.T) {
	now := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	live := "darwin:LIVE"
	root := t.TempDir()
	yaml := fmt.Sprintf(`schema_version: "2.0"
host_id: %s
reviewed_at: %s
valid_until: %s
headroom:
  warn_free_gib: 300
  critical_free_gib: 150
  protected_reserve_gib: 150
  growth_warn_gib_per_hour: 100
plans:
  max_age_minutes: 30
automatic:
  max_items: 500
  max_bytes_gib: 200
classes:
  cache:
    eligibility: auto
    handler: bounded_tree
    handler_parameters:
      discovery:
        mode: bounded
      sub_actions: []
    roots:
      - path: /tmp/cache
        max_depth: 5
        all_children: false
        exclude_names: []
    name_globs: []
    protect_markers: []
    disposable_markers: []
    sentinels: {}
    require_sentinels: []
    age:
      source: self
      min_age_hours: 24
      exclude_globs: []
    exact_pins: []
    coverage:
      min_discovered_items: 1
      min_matched_items: 1
    description: cache
`, live, now.Add(-time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
	writeConfig(t, root, yaml)
	if got := Resolve(root, &live, now).Identity.State; got != "ready" {
		t.Fatalf("YAML state=%s", got)
	}
	duplicate := strings.Replace(yaml, "  warn_free_gib: 300", "  warn_free_gib: 300\n  warn_free_gib: 301", 1)
	writeConfig(t, root, duplicate)
	if got := Resolve(root, &live, now).Identity.State; got != "malformed" {
		t.Fatalf("duplicate-key state=%s", got)
	}
	v1 := strings.Replace(yaml, "schema_version: \"2.0\"\n", "", 1)
	writeConfig(t, root, v1)
	if got := Resolve(root, &live, now).Identity.State; got != "malformed" {
		t.Fatalf("unversioned v1-shaped state=%s", got)
	}
}

func assertAllowedFields(t *testing.T, c contract.Config, state string) {
	t.Helper()
	switch state {
	case "absent":
		if c.Digest != nil || c.HostID != nil || c.Commit != nil || c.Clean != nil || c.ReviewedAt != nil || c.ValidUntil != nil {
			t.Fatalf("absent leaked fields: %+v", c)
		}
	case "malformed":
		if c.HostID != nil || c.ReviewedAt != nil || c.ValidUntil != nil {
			t.Fatalf("malformed claimed parsed prescription: %+v", c)
		}
	default:
		if c.Source == nil || c.Digest == nil || c.HostID == nil || c.ReviewedAt == nil || c.ValidUntil == nil {
			t.Fatalf("%s omitted source identity: %+v", state, c)
		}
		if c.Clean == nil || c.Commit == nil {
			t.Fatalf("%s omitted Git identity: %+v", state, c)
		}
	}
	if c.RemoteFreshness != "unknown" {
		t.Fatalf("remote_freshness=%q", c.RemoteFreshness)
	}
}

func writeConfig(t *testing.T, root, contents string) {
	t.Helper()
	contents = strings.ReplaceAll(contents, `"handler":"cache"`, `"handler":"bounded_tree"`)
	if err := os.MkdirAll(filepath.Join(root, "storage"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "storage", "ephemeral.yaml"), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}
func configJSON(host string, reviewed, valid time.Time, extra string) string {
	return fmt.Sprintf(`{"schema_version":"2.0","host_id":%q,"reviewed_at":%q,"valid_until":%q,"headroom":{"warn_free_gib":300,"critical_free_gib":150,"protected_reserve_gib":150,"growth_warn_gib_per_hour":100},"plans":{"max_age_minutes":30},"automatic":{"max_items":500,"max_bytes_gib":200},"classes":{"cache":{"eligibility":"auto","handler":"cache","handler_parameters":{"discovery":{"mode":"bounded"},"sub_actions":[]},"roots":[{"path":"/tmp/cache","max_depth":5,"all_children":false,"exclude_names":[]}],"name_globs":[],"protect_markers":[],"disposable_markers":[],"sentinels":{},"require_sentinels":[],"age":{"source":"self","min_age_hours":24,"exclude_globs":[]},"exact_pins":[],"coverage":{"min_discovered_items":1,"min_matched_items":1},"description":"cache"}}%s}`, host, reviewed.Format(time.RFC3339), valid.Format(time.RFC3339), extra)
}
func initGit(t *testing.T, root string) {
	t.Helper()
	commands := [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=hostctl-test", "-c", "user.email=hostctl@example.invalid", "commit", "-qm", "fixture"}}
	for _, args := range commands {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
}
func snapshot(t *testing.T, root string) string {
	t.Helper()
	var records []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		digest := ""
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			digest = hex.EncodeToString(sum[:])
		}
		records = append(records, fmt.Sprintf("%s|%d|%o|%d|%s", rel, info.Size(), info.Mode(), info.ModTime().UnixNano(), digest))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(records)
	return strings.Join(records, "\n")
}
