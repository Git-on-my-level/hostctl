package conformance

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/app"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	managedplan "github.com/Git-on-my-level/hostctl/internal/managedfiles/plan"
	"github.com/Git-on-my-level/hostctl/internal/schema"
)

func TestManagedFilesMissingParentEnvelopes(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_STATE_HOME", root)
	lockPath, err := lock.LockPath("managed-files")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	now := harnessNow()
	configPath := filepath.Join(root, "config")
	harnessWriteConfig(t, configPath, harnessConfigJSON(harnessHostID, now.Add(-time.Hour), now.Add(time.Hour), ""))
	sourceContent := []byte("fixture source")
	sourcePath := filepath.Join(root, "document")
	if err := os.WriteFile(sourcePath, sourceContent, 0o600); err != nil {
		t.Fatal(err)
	}
	firstMissing := filepath.Join(root, "unprovisioned")
	parent := filepath.Join(firstMissing, "nested")
	deferredTarget := filepath.Join(parent, "link")
	siblingTarget := filepath.Join(root, "sibling")
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(sourceContent))
	document := fmt.Sprintf(`{
		"schema_version":"1.0", "host_id":%q, "reviewed_at":%q, "valid_until":%q,
		"authorities":{"docs":{"kind":"directory","root":%q}},
		"references":{
			"deferred":{"source":{"authority":"docs","path":"document","kind":"regular_file","sha256":%q,"max_bytes":1024},"target":{"path":%q,"kind":"symlink","link_style":"absolute"},"expect":"current","description":"Missing parent"},
			"sibling":{"source":{"authority":"docs","path":"document","kind":"regular_file","sha256":%q,"max_bytes":1024},"target":{"path":%q,"kind":"symlink","link_style":"absolute"},"expect":"current","description":"Safe sibling"}
		},"coverage":{"min_current":1}
	}`, harnessHostID, now.Add(-time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339), root, digest, deferredTarget, digest, siblingTarget)
	managedDir := filepath.Join(configPath, "managed-files")
	if err := os.Mkdir(managedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(managedDir, "managed-files.json"), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	harnessInitGit(t, configPath)

	a := &app.App{Now: func() time.Time { return now }, Host: harnessHost}
	table := harnessLoadContract(t)
	validator, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	const referenceRefused = "managed_file_reference_refused"
	planPath := filepath.Join(root, "plan.json")
	var doctorParentPath string
	for _, row := range []struct {
		command string
		variant harnessVariant
		exit    int
		code    string
	}{
		{"managed-files.status", variantBase, contract.ExitOK, ""},
		{"managed-files.inventory", variantBase, contract.ExitOK, ""},
		{"managed-files.doctor", variantBase, contract.ExitRefusal, "managed_file_doctor_findings"},
		{"managed-files.plan", variantBase, contract.ExitPartial, referenceRefused},
		{"managed-files.apply", variantDryRun, contract.ExitPartial, referenceRefused},
		{"managed-files.apply", variantBase, contract.ExitPartial, referenceRefused},
		{"managed-files.reverse", variantBase, contract.ExitOK, ""},
	} {
		if !t.Run(row.command+"/"+string(row.variant), func(t *testing.T) {
			command := table.Commands[row.command]
			argv := append(append([]string{}, command.Argv...), "--config", configPath)
			if command.allows("--plan") {
				argv = append(argv, "--plan", planPath)
			}
			if row.variant == variantDryRun {
				argv = append(argv, "--dry-run")
			}
			request, err := a.Parse(argv)
			if err != nil {
				t.Fatal(err)
			}
			envelope, exit := a.Run(request)
			harnessAssertEnvelope(t, command, envelope, exit, row.variant, true)
			harnessAssertDeclaredResultSchema(t, validator, command, envelope, row.variant)
			if exit != row.exit || envelope.Result == nil || (row.code != "" && (len(envelope.Errors) != 1 || envelope.Errors[0].Code != row.code)) {
				t.Fatalf("exit=%d envelope=%+v", exit, envelope)
			}

			data, err := contract.Marshal(envelope)
			if err != nil {
				t.Fatal(err)
			}
			result := harnessAssertSingleJSONObject(t, row.command, data)["result"].(map[string]any)
			switch row.command {
			case "managed-files.status", "managed-files.inventory":
				references := result["references"].([]any)
				for i, name := range []string{"deferred", "sibling"} {
					ref := references[i].(map[string]any)
					obs := ref["observation"].(map[string]any)
					if ref["name"] != name || obs["state"] != "absent" ||
						(name == "deferred" && obs["parent_path"] != firstMissing) || (name == "sibling" && obs["parent_path"] != nil) {
						t.Fatalf("reference=%v", ref)
					}
				}
			case "managed-files.doctor":
				found := false
				for _, value := range result["findings"].([]any) {
					finding := value.(map[string]any)
					if finding["code"] != "managed_file_parent_missing" {
						continue
					}
					evidence := finding["evidence"].(map[string]any)
					if finding["severity"] != "critical" || evidence["reference"] != "deferred" || evidence["target_path"] != deferredTarget || evidence["parent_path"] != firstMissing {
						t.Fatalf("finding=%v", finding)
					}
					doctorParentPath = evidence["parent_path"].(string)
					t.Logf("doctor evidence: %v", evidence)
					found = true
				}
				if !found {
					t.Fatalf("missing parent finding in %v", result["findings"])
				}
			case "managed-files.plan":
				artifact := envelope.Result.(managedplan.Artifact)
				t.Logf("plan refusals: %v", result["refusals"])
				want := managedplan.ReferenceRefusal{Name: "deferred", State: "parent_missing", TargetPath: deferredTarget, ParentPath: doctorParentPath}
				if artifact.DeferredCount != 1 || len(artifact.Refusals) != 1 || artifact.Refusals[0] != want || len(artifact.Actions) != 1 || artifact.Actions[0].Name != "sibling" {
					t.Fatalf("artifact=%+v", artifact)
				}
				data, err := json.Marshal(artifact)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(planPath, data, 0o600); err != nil {
					t.Fatal(err)
				}
			case "managed-files.apply":
				if row.variant == variantDryRun {
					actions := result["actions"].([]any)
					if len(actions) != 1 || actions[0].(map[string]any)["name"] != "sibling" || actions[0].(map[string]any)["result"] != "would_apply" || result["mutated"] != false {
						t.Fatalf("dry-run result=%v", result)
					}
					if _, err := os.Lstat(result["receipt_path"].(string)); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("dry run should not create a receipt, lstat err=%v", err)
					}
				}
			}

			if row.command == "managed-files.apply" && row.variant == variantBase {
				if link, err := os.Readlink(siblingTarget); err != nil || link != sourcePath {
					t.Fatalf("sibling link=%q err=%v", link, err)
				}
			} else if _, err := os.Lstat(siblingTarget); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("sibling should be absent, lstat err=%v", err)
			}
		}) {
			t.FailNow()
		}
	}
	if _, err := os.Lstat(parent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deferred parent should still be absent, lstat err=%v", err)
	}

	t.Run("EACCES defers only the indeterminate target", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can search the permission-denied fixture")
		}
		if err := os.Mkdir(firstMissing, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Remove(firstMissing); err != nil {
				t.Error(err)
			}
		})
		target := deferredTarget
		if _, err := os.Lstat(filepath.Dir(target)); !errors.Is(err, syscall.EACCES) {
			t.Fatalf("parent lstat: want EACCES, got %v", err)
		}
		if _, err := os.Lstat(target); !errors.Is(err, syscall.EACCES) {
			t.Fatalf("target lstat: want EACCES, got %v", err)
		}

		command := table.Commands["managed-files.plan"]
		request, err := a.Parse(append(append([]string{}, command.Argv...), "--config", configPath))
		if err != nil {
			t.Fatal(err)
		}
		envelope, exit := a.Run(request)
		harnessAssertEnvelope(t, command, envelope, exit, variantBase, true)
		harnessAssertDeclaredResultSchema(t, validator, command, envelope, variantBase)
		data, err := json.Marshal(envelope.Result)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("exit=%d result=%s", exit, data)
		if exit != contract.ExitPartial || len(envelope.Errors) != 1 || envelope.Errors[0].Code != referenceRefused {
			t.Fatalf("exit=%d errors=%+v", exit, envelope.Errors)
		}
		artifact := envelope.Result.(managedplan.Artifact)
		want := managedplan.ReferenceRefusal{Name: "deferred", TargetPath: target, State: "indeterminate"}
		if artifact.DeferredCount != 1 || len(artifact.Refusals) != 1 || artifact.Refusals[0] != want ||
			len(artifact.Actions) != 1 || artifact.Actions[0].Name != "sibling" || artifact.Actions[0].Prior.State != "absent" {
			t.Fatalf("artifact=%+v", artifact)
		}
	})

	t.Run("non-directory parent refuses the plan", func(t *testing.T) {
		if err := os.Mkdir(firstMissing, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(parent, []byte("unmanaged file"), 0o600); err != nil {
			t.Fatal(err)
		}
		command := table.Commands["managed-files.plan"]
		request, err := a.Parse(append(append([]string{}, command.Argv...), "--config", configPath))
		if err != nil {
			t.Fatal(err)
		}
		envelope, exit := a.Run(request)
		harnessAssertEnvelope(t, command, envelope, exit, variantBase, true)
		if exit != contract.ExitRefusal || envelope.Result != nil || len(envelope.Errors) != 1 || envelope.Errors[0].Code != "managed_file_plan_refused" {
			t.Fatalf("exit=%d envelope=%+v", exit, envelope)
		}
	})
}
