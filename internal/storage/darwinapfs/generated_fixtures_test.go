package darwinapfs

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

func TestGeneratedFixtureProofWaivesOnlyExactPublicBytes(t *testing.T) {
	for _, target := range []string{"node_modules", ".build/checkouts"} {
		for _, kind := range []string{"exact", "modified", "extra_secret", "store_root_secret", "symlink", "no_proof"} {
			t.Run(target+"/"+kind, func(t *testing.T) {
				repo := t.TempDir()
				root := filepath.Join(repo, target)
				path := filepath.Join(root, "pkg", ".local.env")
				if target == ".build/checkouts" {
					path = filepath.Join(root, "pkg", ".npmrc")
				}
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				public := []byte("PUBLIC_SAMPLE=example\n")
				if err := os.WriteFile(path, public, 0600); err != nil {
					t.Fatal(err)
				}
				rel, _ := filepath.Rel(root, path)
				proofs := []config.GeneratedFixtureProof{{Path: filepath.ToSlash(rel), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(public))}}
				switch kind {
				case "modified":
					os.WriteFile(path, []byte("PRIVATE_TOKEN=planted-private-value\n"), 0600)
				case "extra_secret":
					os.WriteFile(filepath.Join(root, "pkg", "id_rsa"), []byte("planted-private-value\n"), 0600)
				case "store_root_secret":
					os.WriteFile(filepath.Join(root, ".env"), public, 0600)
				case "symlink":
					os.Rename(path, path+"-sample")
					os.Symlink(filepath.Base(path)+"-sample", path)
				case "no_proof":
					proofs = nil
				}
				v := newQuiet().ProbeGeneratedFixtureCredentials(context.Background(), root, proofs)
				if v.Safe != (kind == "exact") {
					t.Fatalf("verdict=%+v", v)
				}
				if strings.Contains(v.Detail, "planted-private-value") || strings.Contains(v.Detail, "PUBLIC_SAMPLE") {
					t.Fatal("credential content escaped into diagnostic")
				}
			})
		}
	}
}

func TestGeneratedFixtureProofNativeFinalRecheckRetainsChangedFile(t *testing.T) {
	public := "PUBLIC_SAMPLE=example\n"
	repo := newGitProbeFixture(t, "node_modules/pkg/.local.env", public, "node_modules/\n")
	root := filepath.Join(repo, "node_modules")
	proofs := []config.GeneratedFixtureProof{{Path: "pkg/.local.env", SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(public)))}}
	a := newQuiet()
	a.ApplyRunner = applyRunnerFunc(func(ctx context.Context, tool string, args ...string) (ApplyProbeOutput, error) {
		if tool == lsofPath {
			return ApplyProbeOutput{ExitCode: 1}, errors.New("test fixture has no handles")
		}
		return ExecApplyProbeRunner{}.Run(ctx, tool, args...)
	})
	if v := a.ProbeApplySafetyWithGeneratedFixtures(context.Background(), root, proofs); !v.Safe {
		t.Fatalf("known fixture refused: %+v", v)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", ".local.env"), []byte("PRIVATE_TOKEN=planted-private-value"), 0600); err != nil {
		t.Fatal(err)
	}
	if v := a.ProbeApplySafetyWithGeneratedFixtures(context.Background(), root, proofs); v.Safe || v.Code != "ignored_credential_marker" {
		t.Fatalf("changed fixture accepted: %+v", v)
	}
	outside := filepath.Join(repo, "source")
	if err := os.Mkdir(outside, 0700); err != nil {
		t.Fatal(err)
	}
	if v := a.ProbeGeneratedFixtureCredentials(context.Background(), outside, proofs); v.Safe {
		t.Fatalf("nongenerated source accepted: %+v", v)
	}
}

func TestGeneratedFixtureProofFinalGateRemainsMandatoryOutsideRepository(t *testing.T) {
	root := filepath.Join(t.TempDir(), "node_modules")
	path := filepath.Join(root, "pkg", ".local.env")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	public := []byte("PUBLIC_SAMPLE=example\n")
	if err := os.WriteFile(path, public, 0600); err != nil {
		t.Fatal(err)
	}
	proofs := []config.GeneratedFixtureProof{{Path: "pkg/.local.env", SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(public))}}
	a := newQuiet()
	a.ApplyRunner = applyRunnerFunc(func(ctx context.Context, tool string, args ...string) (ApplyProbeOutput, error) {
		if tool == lsofPath {
			return ApplyProbeOutput{ExitCode: 1}, errors.New("test fixture has no handles")
		}
		return ExecApplyProbeRunner{}.Run(ctx, tool, args...)
	})
	if v := a.ProbeApplySafetyWithGeneratedFixtures(context.Background(), root, proofs); !v.Safe {
		t.Fatalf("public fixture outside repository refused: %+v", v)
	}
	if err := os.WriteFile(path, []byte("PRIVATE_TOKEN=planted-private-value"), 0600); err != nil {
		t.Fatal(err)
	}
	if v := a.ProbeApplySafetyWithGeneratedFixtures(context.Background(), root, proofs); v.Safe || v.Code != "ignored_credential_marker" {
		t.Fatalf("outside-repository early return bypassed fixture: %+v", v)
	}
	if err := os.WriteFile(path, public, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".npmrc"), []byte("planted-private-value"), 0600); err != nil {
		t.Fatal(err)
	}
	if v := a.ProbeApplySafetyWithGeneratedFixtures(context.Background(), root, proofs); v.Safe || v.Code != "ignored_credential_marker" {
		t.Fatalf("outside-repository early return bypassed extra credential: %+v", v)
	}
}

func TestGeneratedFixtureProbePreservesSwiftDependencyContextAndFinalScope(t *testing.T) {
	public := "registry=https://public.example.invalid\n"
	repo := newGitProbeFixture(t, ".build/checkouts/posthog/.npmrc", public, ".build/\n")
	root := filepath.Join(repo, ".build", "checkouts")
	proofs := []config.GeneratedFixtureProof{{Path: "posthog/.npmrc", SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(public)))}}
	for _, rel := range []string{
		"GRDB/SQLiteCustom/src/sqlite/vsixtest/test.pfx",
		"Sparkle/test-pubkey.pem",
		"firebase/module/credentials/.env",
	} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("synthetic fixture\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a := newQuiet()
	a.ApplyRunner = applyRunnerFunc(func(ctx context.Context, tool string, args ...string) (ApplyProbeOutput, error) {
		if tool == lsofPath {
			return ApplyProbeOutput{ExitCode: 1}, errors.New("test fixture has no handles")
		}
		return ExecApplyProbeRunner{}.Run(ctx, tool, args...)
	})
	checkBoth := func(wantSafe bool) {
		t.Helper()
		plan := a.ProbeGeneratedFixtureCredentials(context.Background(), root, proofs)
		final := a.ProbeApplySafetyWithGeneratedFixtures(context.Background(), root, proofs)
		if plan.Safe != wantSafe || final.Safe != wantSafe {
			t.Fatalf("plan/final scope differs: plan=%+v final=%+v wantSafe=%v", plan, final, wantSafe)
		}
		if !wantSafe && (plan.Code != "ignored_credential_marker" || final.Code != "ignored_credential_marker") {
			t.Fatalf("credential veto differs: plan=%+v final=%+v", plan, final)
		}
	}
	// These deeper entries are outside the existing depth-two assurance, and
	// dependency certificate suffixes already follow the final gate's policy.
	checkBoth(true)
	if err := os.WriteFile(filepath.Join(root, "posthog", ".npmrc"), []byte("planted private credential\n"), 0600); err != nil {
		t.Fatal(err)
	}
	checkBoth(false)
	if err := os.WriteFile(filepath.Join(root, "posthog", ".npmrc"), []byte(public), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("planted private credential\n"), 0600); err != nil {
		t.Fatal(err)
	}
	checkBoth(false)
}
