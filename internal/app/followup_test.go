package app

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
)

func TestFollowupSelectionsAcrossDeclaredCommands(t *testing.T) {
	table, err := loadContractTable()
	if err != nil {
		t.Fatal(err)
	}
	a := &App{}
	origin := Request{ConfigPath: "/config with spaces", Class: "selected", Overwrite: true, Attended: true, Acknowledgements: []string{"approval.json"}}
	for name, command := range table.Commands {
		t.Run(name, func(t *testing.T) {
			argv := append([]string{"hostctl"}, command.Argv...)
			for _, flag := range command.RequiredFlags {
				value := "supplied"
				switch flag {
				case "--bytes":
					value = "1024"
				case "--operation":
					value = "install"
				}
				argv = append(argv, flag, value)
			}
			before := append([]string{}, argv...)
			initial, err := a.Parse(argv[1:])
			if err != nil {
				t.Fatal(err)
			}
			got := a.scopeFollowupArgv(origin, argv)
			parsed, err := a.Parse(got[1:])
			if err != nil {
				t.Fatalf("follow-up %v: %v", got, err)
			}
			if !reflect.DeepEqual(argv, before) || !reflect.DeepEqual(a.scopeFollowupArgv(origin, got), got) {
				t.Fatal("follow-up changed shared argv or is not idempotent")
			}
			for _, flag := range command.Flags {
				switch flag {
				case "--config":
					want := initial.ConfigPath
					if want == "" {
						want = origin.ConfigPath
					}
					if parsed.ConfigPath != want {
						t.Errorf("config=%q want %q", parsed.ConfigPath, want)
					}
				case "--class":
					want := initial.Class
					if want == "" {
						want = origin.Class
					}
					if parsed.Class != want {
						t.Errorf("class=%q want %q", parsed.Class, want)
					}
				}
			}
			parsed.ConfigPath, parsed.Class = initial.ConfigPath, initial.Class
			if !reflect.DeepEqual(parsed, initial) {
				t.Fatalf("changed non-selector fields: %+v vs %+v", parsed, initial)
			}
		})
	}
}

func TestDoctorFollowupsKeepConfigAndClassThroughPlan(t *testing.T) {
	now := fixtureNow()
	hostID := "darwin:followup"
	root := filepath.Join(t.TempDir(), "reviewed config")
	var document map[string]any
	if err := json.Unmarshal([]byte(appConfig(hostID, now.Add(-time.Hour), now.Add(time.Hour), "")), &document); err != nil {
		t.Fatal(err)
	}
	classes := document["classes"].(map[string]any)
	other := map[string]any{}
	for key, value := range classes["cache"].(map[string]any) {
		other[key] = value
	}
	other["roots"] = []any{map[string]any{"path": t.TempDir(), "max_depth": 1, "all_children": false, "exclude_names": []string{}}}
	classes["unselected"] = other
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	appWriteConfig(t, root, string(data))
	appInitGit(t, root)
	a := doctorTestApp(t, now, hostID)
	before := appSnapshot(t, root)
	envelope, exit := a.Run(Request{Command: "storage.doctor", ConfigPath: root, Class: "cache"})
	if exit != contract.ExitOK {
		t.Fatalf("doctor: exit=%d errors=%v", exit, envelope.Errors)
	}
	followed := false
	for _, action := range envelope.NextActions {
		if action.Code != "next_storage_plan" {
			continue
		}
		request, err := a.Parse(action.Details["argv"].([]string)[1:])
		if err != nil {
			t.Fatal(err)
		}
		plan, exit := a.Run(request)
		if exit != contract.ExitOK {
			t.Fatalf("suggested plan: exit=%d errors=%v", exit, plan.Errors)
		}
		artifact := plan.Result.(storageplan.Artifact)
		if !reflect.DeepEqual(artifact.StorageClasses, []string{"cache"}) {
			t.Fatalf("plan broadened scope: %v", artifact.StorageClasses)
		}
		if request.ConfigPath != root {
			t.Fatal("plan lost explicit config")
		}
		followed = true
	}
	if !followed {
		t.Fatal("doctor supplied no planning follow-up")
	}
	if after := appSnapshot(t, root); after != before {
		t.Fatal("read-only journey mutated config")
	}
}

func TestWholeHostDoctorRowsRetainExplicitConfig(t *testing.T) {
	a := doctorTestApp(t, fixtureNow(), "darwin:followup")
	for _, root := range []string{filepath.Join(t.TempDir(), "missing config"), filepath.Join(t.TempDir(), "second config"), ""} {
		envelope, _ := a.Run(Request{Command: "doctor", ConfigPath: root})
		for name, row := range doctorRows(t, envelope) {
			request, err := a.Parse(row.Argv[1:])
			if err != nil {
				t.Fatal(err)
			}
			want := root
			if name == "config-source" {
				want = ""
			}
			if request.ConfigPath != want {
				t.Errorf("%s config=%q want %q", name, request.ConfigPath, want)
			}
		}
	}
}
