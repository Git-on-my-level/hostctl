package vcs

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeliveredIgnoredArchiveReverifiedBeforeRemoval(t *testing.T) {
	for _, artifact := range []bool{false, true} {
		for _, scenario := range []string{"clean", "truncate-before-remove", "truncate-after-pin", "truncate-final", "rewrite-final", "delete-final", "symlink-final", "replace-bundle-final", "replace-root-final"} {
			t.Run(fmt.Sprintf("artifact=%t/%s", artifact, scenario), func(t *testing.T) {
				root, _, main, run := salvageRemoteFixture(t)
				tree := filepath.Join(root, "delivered")
				run(main, "worktree", "add", "-q", "--detach", tree, "main")
				const rel = ".local/agent-tasks/request.json"
				payload := []byte("unique ignored agent scratch")
				if err := os.WriteFile(filepath.Join(main, ".git", "info", "exclude"), []byte(".local/\n"), 0600); err != nil {
					t.Fatal(err)
				}
				source := filepath.Join(tree, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(source), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(source, payload, 0600); err != nil {
					t.Fatal(err)
				}
				if artifact {
					if err := os.WriteFile(filepath.Join(tree, "agent-brief.md"), []byte("known artifact"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				archiveRoot := filepath.Join(root, "salvage")
				tampered := false
				corrupt := func() error {
					entries, err := os.ReadDir(archiveRoot)
					if err != nil {
						return err
					}
					if len(entries) != 1 {
						return fmt.Errorf("expected exactly one published bundle: %d", len(entries))
					}
					bundle := filepath.Join(archiveRoot, entries[0].Name())
					original, err := os.Lstat(bundle)
					if err != nil {
						return err
					}
					archived := filepath.Join(bundle, "ignored", filepath.FromSlash(rel))
					switch {
					case strings.HasPrefix(scenario, "truncate-"):
						err = os.Truncate(archived, 1)
					case scenario == "rewrite-final":
						err = os.WriteFile(archived, bytes.Repeat([]byte("x"), len(payload)), 0600)
					case scenario == "delete-final":
						err = os.Remove(archived)
					case scenario == "symlink-final":
						if err = os.Remove(archived); err == nil {
							err = os.Symlink(source, archived)
						}
					case scenario == "replace-bundle-final":
						err = os.Rename(bundle, bundle+"-original")
						if err == nil {
							err = os.MkdirAll(filepath.Dir(archived), 0700)
						}
						if err == nil {
							err = os.WriteFile(archived, payload, 0600)
						}
					case scenario == "replace-root-final":
						err = os.Rename(archiveRoot, archiveRoot+"-original")
						if err == nil {
							err = os.MkdirAll(filepath.Dir(archived), 0700)
						}
						if err == nil {
							err = os.WriteFile(archived, payload, 0600)
						}
					default:
						return fmt.Errorf("unexpected corruption scenario %s", scenario)
					}
					if err != nil {
						return err
					}
					if !strings.HasPrefix(scenario, "replace-") {
						current, err := os.Lstat(bundle)
						if err != nil {
							return err
						}
						if !os.SameFile(original, current) {
							return fmt.Errorf("fixture changed bundle inode unexpectedly")
						}
					}
					tampered = true
					return nil
				}
				opts := SalvageOptions{Remote: "origin", AllowDeliveredRemoval: true, IgnorableUntracked: []string{"agent-brief.md"}, CaptureIgnored: func(ctx context.Context, path string) (map[string][]byte, error) {
					data, err := os.ReadFile(filepath.Join(path, filepath.FromSlash(rel)))
					if err != nil {
						return nil, err
					}
					return map[string][]byte{rel: data}, nil
				}}
				if scenario == "truncate-before-remove" {
					opts.BeforeRemove = func(context.Context, string) error { return corrupt() }
				}
				if scenario == "truncate-after-pin" {
					opts.afterPin = func(string) error { return corrupt() }
				}
				finalCalls := 0
				opts.FinalContentActivity = func(context.Context, string) error {
					finalCalls++
					if artifact {
						if _, err := os.Lstat(filepath.Join(tree, "agent-brief.md")); !os.IsNotExist(err) {
							t.Fatal("final callback preceded artifact archival")
						}
					}
					if strings.HasSuffix(scenario, "-final") {
						return corrupt()
					}
					return nil
				}
				result, err := RemoveLinkedJudgedSalvagingContext(t.Context(), tree, archiveRoot, time.Now(), opts)
				if finalCalls != 1 {
					t.Fatalf("final callback calls=%d: %v", finalCalls, err)
				}
				if scenario == "clean" {
					if err != nil || !result.Removed {
						t.Fatalf("valid archive kept: %+v %v", result, err)
					}
					if _, err := os.Stat(tree); !os.IsNotExist(err) {
						t.Fatalf("tree was not removed: %v", err)
					}
				} else {
					if !tampered || err == nil || result.Removed || result.Bundle == "" {
						t.Fatalf("tampered archive allowed removal: %+v %v", result, err)
					}
					if !strings.Contains(err.Error(), "archive verification failed") && !strings.Contains(err.Error(), "publication identity changed") {
						t.Fatalf("unexpected refusal: %v", err)
					}
					data, readErr := os.ReadFile(source)
					if readErr != nil || !bytes.Equal(data, payload) {
						t.Fatalf("original scratch lost: %v", readErr)
					}
					if registered, err := IsRegisteredLinkedContext(context.Background(), tree); err != nil || !registered {
						t.Fatalf("tree registration lost: %v %v", registered, err)
					}
				}
			})
		}
	}
}
