package app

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

	"hostctl/internal/config"
	"hostctl/internal/contract"
	"hostctl/internal/storage/darwinapfs"
)

type fakeStorage struct{ calls int }

func (f *fakeStorage) Observe() (darwinapfs.Observation, error) {
	t := time.Date(2026, 8, 18, 12, 0, f.calls, 0, time.UTC)
	f.calls++
	uuid := "container-uuid"
	mount := "/"
	volumeUUID := "volume-uuid"
	volumeUsed := int64(100 << 30)
	return darwinapfs.Observation{AdapterID: darwinapfs.AdapterID, AdapterVersion: darwinapfs.AdapterVersion, ObservedAt: t.Format(time.RFC3339Nano), ContainerReference: "disk3", ContainerUUID: &uuid, TotalBytes: 1000 << 30, FreeBytes: 500 << 30, UsedBytes: 500 << 30, AllocationUnit: 4096, Volumes: []darwinapfs.Volume{{DeviceIdentifier: "disk3s1", UUID: &volumeUUID, Name: "Root", MountPoint: &mount, UsedBytes: &volumeUsed}}, Evidence: []string{"fixture"}}, nil
}

func TestV2HostFixturesParseAndEvaluate(t *testing.T) {
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	for _, fixture := range []string{"storage-m5-v2.json", "storage-m4-air-v2.json"} {
		t.Run(fixture, func(t *testing.T) {
			target := t.TempDir()
			prepareHostFixture(t, target, fixture)
			data, err := os.ReadFile(filepath.Join("testdata", fixture))
			if err != nil {
				t.Fatal(err)
			}
			contents := strings.ReplaceAll(string(data), "__ROOT__", target)
			configRoot := t.TempDir()
			appWriteConfig(t, configRoot, contents)
			appInitGit(t, configRoot)
			host := "darwin:LIVE"
			source := config.Resolve(configRoot, &host, now)
			if source.Identity.State != "ready" || source.Storage == nil {
				t.Fatalf("fixture did not parse: %+v", source.Identity)
			}
			reports := evaluateClasses(source.Storage, now)
			if len(reports) != len(source.Storage.Classes) {
				t.Fatalf("evaluated %d classes want %d", len(reports), len(source.Storage.Classes))
			}
			for name, report := range reports {
				if report.State != "healthy" {
					t.Fatalf("class %s state=%s report=%+v", name, report.State, report)
				}
			}
			if fixture == "storage-m4-air-v2.json" {
				if reports["tier1_artifacts"].Eligible != 1 {
					t.Fatalf("Git sentinel class eligible=%d", reports["tier1_artifacts"].Eligible)
				}
				for _, retained := range reports["tier4_identities"].Retained {
					if retained.Identifier == "com.omi.omi-beta156-deadzone" && retained.Reason == "exact_pin" {
						t.Fatal("exact pin used substring matching")
					}
				}
			}
		})
	}
}

func prepareHostFixture(t *testing.T, root, fixture string) {
	t.Helper()
	if fixture == "storage-m5-v2.json" {
		for _, path := range []string{filepath.Join(root, "m5", "cache-one"), filepath.Join(root, "m5", "marked")} {
			if err := os.MkdirAll(path, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(root, "m5", "marked", ".macctl-disposable"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, name := range []string{"tier1", "tier2", "tier3", "tier4", "tier5"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	worktree := filepath.Join(root, "tier1", "worktree")
	if err := os.MkdirAll(filepath.Join(worktree, ".build"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, ".gitignore"), []byte(".build/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "Package.swift"), []byte("// fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	appInitGit(t, worktree)
	if err := os.Mkdir(filepath.Join(root, "tier2", "protected"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tier2", "protected", "DISK_SPACE_KEEP"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "tier3", "container"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"com.omi.omi-beta", "com.omi.omi-beta156-deadzone", "recent"} {
		if err := os.Mkdir(filepath.Join(root, "tier4", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}
func (f *fakeStorage) Growth(start, end darwinapfs.Observation) (darwinapfs.Growth, error) {
	return darwinapfs.New().Growth(start, end)
}
func (f *fakeStorage) Capabilities(o *darwinapfs.Observation, err error, now time.Time) contract.CapabilitySet {
	return darwinapfs.New().Capabilities(o, err, now)
}

func TestConfigStatesCommandExitAndNoMutation(t *testing.T) {
	now := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	hostID := "darwin:LIVE"
	setups := []struct {
		name  string
		setup func(*testing.T, string) string
	}{
		{"ready", func(t *testing.T, root string) string {
			appWriteConfig(t, root, appConfig(hostID, now.Add(-time.Hour), now.Add(time.Hour), ""))
			appInitGit(t, root)
			return root
		}},
		{"absent", func(t *testing.T, root string) string { return filepath.Join(root, "missing") }},
		{"malformed", func(t *testing.T, root string) string {
			appWriteConfig(t, root, appConfig(hostID, now.Add(-time.Hour), now.Add(time.Hour), `,"unknown":true`))
			return root
		}},
		{"host_mismatch", func(t *testing.T, root string) string {
			appWriteConfig(t, root, appConfig("darwin:OTHER", now.Add(-time.Hour), now.Add(time.Hour), ""))
			appInitGit(t, root)
			return root
		}},
		{"dirty", func(t *testing.T, root string) string {
			appWriteConfig(t, root, appConfig(hostID, now.Add(-time.Hour), now.Add(time.Hour), ""))
			appInitGit(t, root)
			if err := os.WriteFile(filepath.Join(root, "dirty"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			return root
		}},
		{"stale", func(t *testing.T, root string) string {
			appWriteConfig(t, root, appConfig(hostID, now.Add(-2*time.Hour), now.Add(-time.Hour), ""))
			appInitGit(t, root)
			return root
		}},
	}
	for _, setup := range setups {
		t.Run(setup.name, func(t *testing.T) {
			root := t.TempDir()
			configPath := setup.setup(t, root)
			commands := []struct {
				command  string
				wantExit int
			}{{"storage.status", 0}, {"storage.inventory", 0}, {"storage.doctor", 4}, {"storage.plan", 4}}
			if setup.name == "ready" {
				commands[2].wantExit = 0
				commands[3].wantExit = 0
			}
			for _, command := range commands {
				t.Run(command.command, func(t *testing.T) {
					before := appSnapshot(t, root)
					storage := &fakeStorage{}
					a := &App{Now: func() time.Time { return now }, Sleep: func(time.Duration) {}, Storage: storage, Host: func() contract.Host {
						evidence := "fixture"
						return contract.Host{ID: &hostID, Basis: "probe", Evidence: &evidence}
					}}
					envelope, exit := a.Run(Request{Command: command.command, ConfigPath: configPath})
					if exit != command.wantExit {
						t.Fatalf("exit=%d want=%d envelope=%+v", exit, command.wantExit, envelope)
					}
					if envelope.Config.State != setup.name {
						t.Fatalf("state=%s want=%s", envelope.Config.State, setup.name)
					}
					if after := appSnapshot(t, root); before != after {
						t.Fatalf("command mutated config source\nbefore=%s\nafter=%s", before, after)
					}
					if command.command == "storage.status" {
						result := envelope.Result.(map[string]any)
						headroom := result["headroom"].(map[string]any)
						if setup.name == "ready" && headroom["warn_free_bytes"] == nil {
							t.Fatal("ready status omitted prescription threshold")
						}
						if setup.name != "ready" && headroom["warn_free_bytes"] != nil {
							t.Fatalf("%s status invented prescription threshold", setup.name)
						}
					}
				})
			}
		})
	}
}

func TestParseRejectsOutOfScopeCommands(t *testing.T) {
	a := New()
	for _, args := range [][]string{{"storage", "apply"}, {"secrets", "status"}} {
		if _, err := a.Parse(args); err == nil {
			t.Fatalf("Parse(%v) succeeded", args)
		}
	}
	if request, err := a.Parse([]string{"storage", "plan"}); err != nil || request.Command != "storage.plan" {
		t.Fatalf("storage plan parse=%+v err=%v", request, err)
	}
	request, err := a.Parse([]string{"--output", "text", "version"})
	if err != nil || request.Output != "text" {
		t.Fatalf("text output parse=%+v err=%v", request, err)
	}
	if _, err := a.Parse([]string{"--output", "xml", "version"}); err == nil {
		t.Fatal("unsupported output format succeeded")
	}
}

func appWriteConfig(t *testing.T, root, contents string) {
	t.Helper()
	contents = strings.ReplaceAll(contents, `"handler":"cache"`, `"handler":"bounded_tree"`)
	if err := os.MkdirAll(filepath.Join(root, "storage"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "storage", "ephemeral.yaml"), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}
func appConfig(host string, reviewed, valid time.Time, extra string) string {
	return fmt.Sprintf(`{"schema_version":"2.0","host_id":%q,"reviewed_at":%q,"valid_until":%q,"headroom":{"warn_free_gib":300,"critical_free_gib":150,"protected_reserve_gib":150,"growth_warn_gib_per_hour":100},"plans":{"max_age_minutes":30},"automatic":{"max_items":500,"max_bytes_gib":200},"classes":{"cache":{"eligibility":"auto","handler":"cache","handler_parameters":{"discovery":{"mode":"bounded"},"sub_actions":[]},"roots":[{"path":"/tmp","max_depth":1,"all_children":false,"exclude_names":[]}],"name_globs":[],"protect_markers":[],"disposable_markers":[],"sentinels":{},"require_sentinels":[],"age":{"source":"self","min_age_hours":24,"exclude_globs":[]},"exact_pins":[],"coverage":{"min_discovered_items":0,"allow_no_matches":{"reason":"test fixture intentionally matches nothing","expires_at":"2027-01-01T00:00:00Z"}},"description":"cache"}}%s}`, host, reviewed.Format(time.RFC3339), valid.Format(time.RFC3339), extra)
}
func appInitGit(t *testing.T, root string) {
	t.Helper()
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=hostctl-test", "-c", "user.email=hostctl@example.invalid", "commit", "-qm", "fixture"}} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
}
func appSnapshot(t *testing.T, root string) string {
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
