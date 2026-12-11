package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/configsource"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

func TestStatusAndDoctorExposeSharedRefHazardsWithoutRefusingReadySource(t *testing.T) {
	// Class doctors must never consult the operator's live runtime lock tree.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	now := fixtureNow()
	hostID := "darwin:LIVE"
	a := doctorTestApp(t, now, hostID)
	paths, err := a.SourcePaths()
	if err != nil {
		t.Fatal(err)
	}
	storageJSON := strings.ReplaceAll(appConfig(hostID, now.Add(-time.Hour), now.Add(time.Hour), ""), `"handler":"cache"`, `"handler":"bounded_tree"`)
	remote := scheduleRemote(t, storageJSON)
	if _, err := configsource.Init(paths, remote, "main", now); err != nil {
		t.Fatal(err)
	}
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(gittool.Path, append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run(remote, "branch", "hostctl-reviewed", "HEAD")
	linked := filepath.Join(t.TempDir(), "linked")
	run(paths.Checkout, "worktree", "add", "--detach", linked, "HEAD")
	run(linked, "fetch", "--prune", "origin", "+refs/heads/*:refs/remotes/origin/*")
	before := appSnapshot(t, paths.Base)
	wantCodes := []string{"config_source_reserved_ref_collision", "config_source_linked_worktrees"}
	for _, command := range []string{"config.source.status", "doctor"} {
		envelope, exit := a.Run(Request{Command: command})
		if exit != contract.ExitOK || !envelope.OK || !reflect.DeepEqual(messageCodes(envelope.Warnings), wantCodes) {
			storage, _ := a.Run(Request{Command: "storage.doctor"})
			t.Fatalf("%s exit=%d warnings=%+v errors=%+v storage=%+v", command, exit, envelope.Warnings, envelope.Errors, storage)
		}
		if command == "doctor" {
			row := doctorRows(t, envelope)["config-source"]
			if row.State != "healthy" || !reflect.DeepEqual(row.WarningCodes, wantCodes) {
				t.Fatalf("doctor source row=%+v", row)
			}
		}
	}
	if after := appSnapshot(t, paths.Base); after != before {
		t.Fatal("status/doctor mutated the managed source")
	}
}
