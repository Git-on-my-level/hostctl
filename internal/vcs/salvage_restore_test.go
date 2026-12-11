package vcs

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

func TestSalvageRestoreCommandExecutesExistingPayloadSteps(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		ignored, untracked, dirty bool
	}{
		{name: "ignored-only", ignored: true},
		{name: "untracked-only", untracked: true},
		{name: "mixed", ignored: true, untracked: true},
		{name: "tracked-and-ignored", ignored: true, dirty: true},
		{name: "tracked-only", dirty: true},
		{name: "empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, _, main, run := salvageRemoteFixture(t)
			// Both the repository path and the destination need real shell quoting.
			quotedMain := filepath.Join(root, "primary's checkout")
			if err := os.Rename(main, quotedMain); err != nil {
				t.Fatal(err)
			}
			main = quotedMain
			if err := os.WriteFile(filepath.Join(main, "tracked.txt"), []byte("base\n"), 0600); err != nil {
				t.Fatal(err)
			}
			run(main, "add", "tracked.txt")
			run(main, "commit", "-qm", "tracked fixture")
			run(main, "push", "-q", "origin", "main")
			tree := filepath.Join(root, "delivered")
			run(main, "worktree", "add", "-q", "--detach", tree, "main")
			if err := os.WriteFile(filepath.Join(main, ".git", "info", "exclude"), []byte(".local/\n"), 0600); err != nil {
				t.Fatal(err)
			}
			const ignoredPath = ".local/agent-tasks/request.json"
			ignoredBytes := []byte("unique ignored scratch\n")
			if tc.ignored {
				full := filepath.Join(tree, filepath.FromSlash(ignoredPath))
				if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, ignoredBytes, 0600); err != nil {
					t.Fatal(err)
				}
			}
			untrackedBytes := []byte("known agent artifact\n")
			if tc.untracked {
				if err := os.WriteFile(filepath.Join(tree, "agent-brief.md"), untrackedBytes, 0600); err != nil {
					t.Fatal(err)
				}
			}
			trackedBytes := []byte("base\n")
			if tc.dirty {
				trackedBytes = []byte("unique tracked edits\n")
				if err := os.WriteFile(filepath.Join(tree, "tracked.txt"), trackedBytes, 0600); err != nil {
					t.Fatal(err)
				}
			}
			opts := SalvageOptions{Remote: "origin", AllowDeliveredRemoval: true, IgnorableUntracked: []string{"agent-brief.md"}, CaptureIgnored: func(ctx context.Context, path string) (map[string][]byte, error) {
				if !tc.ignored {
					return map[string][]byte{}, nil
				}
				data, err := os.ReadFile(filepath.Join(path, filepath.FromSlash(ignoredPath)))
				if err != nil {
					return nil, err
				}
				return map[string][]byte{ignoredPath: data}, nil
			}}
			result, err := RemoveLinkedJudgedSalvagingContext(t.Context(), tree, filepath.Join(root, "salvage"), time.Now(), opts)
			if err != nil || result.Bundle == "" {
				t.Fatalf("bundle: %+v %v", result, err)
			}
			if !tc.dirty {
				if !result.Removed {
					t.Fatal("delivered tree was not removed")
				}
				if _, err := os.Stat(tree); !os.IsNotExist(err) {
					t.Fatalf("source still exists: %v", err)
				}
			}
			data, err := os.ReadFile(filepath.Join(result.Bundle, "manifest.json"))
			if err != nil {
				t.Fatal(err)
			}
			var manifest SalvageManifest
			if err := json.Unmarshal(data, &manifest); err != nil {
				t.Fatal(err)
			}
			_, command, found := strings.Cut(manifest.Restore, "\n")
			if !found {
				t.Fatal("restore command missing")
			}
			for _, payloadDir := range []string{"untracked", "ignored"} {
				info, err := os.Stat(filepath.Join(result.Bundle, payloadDir))
				exists := err == nil && info.IsDir()
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				if strings.Contains(command, "cp -R "+payloadDir+"/.") != exists {
					t.Fatalf("restore steps disagree with bundle payloads: %s", command)
				}
			}
			if strings.Contains(command, " apply --index ") != tc.dirty {
				t.Fatalf("empty or missing tracked patch step: %s", command)
			}
			destination := filepath.Join(root, "restored's tree")
			// Execute the generated command verbatim, substituting only its documented
			// destination placeholder. Its working directory is the published bundle.
			command = strings.ReplaceAll(command, "<dir>", salvageShellQuote(destination))
			cmd := exec.Command("/bin/sh", "-eu", "-c", command)
			cmd.Dir = result.Bundle
			cmd.Env = gittool.ReadEnv()
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("restore failed: %v\n%s\n%s", err, command, output)
			}
			assertFile := func(rel string, want []byte) {
				t.Helper()
				data, err := os.ReadFile(filepath.Join(destination, filepath.FromSlash(rel)))
				if err != nil || !bytes.Equal(data, want) {
					t.Fatalf("restored %s differs: %v", rel, err)
				}
			}
			assertFile("tracked.txt", trackedBytes)
			if tc.ignored {
				assertFile(ignoredPath, ignoredBytes)
			}
			if tc.untracked {
				assertFile("agent-brief.md", untrackedBytes)
			}
			if head, err := HeadCommitContext(t.Context(), destination); err != nil || head != manifest.Head {
				t.Fatalf("restored HEAD %s: %v", head, err)
			}
		})
	}
}
