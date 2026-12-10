package procclaims

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildClaims(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(parent, "checkout")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(parent, "alias")); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, cwd string
		argv, env []string
		claim     bool
	}{
		{name: "container cwd", cwd: parent},
		{name: "checkout cwd", cwd: target, claim: true},
		{name: "sibling prefix", cwd: target + "-other"},
		{name: "cargo manifest", cwd: parent, argv: []string{"cargo", "--manifest-path=checkout/Cargo.toml"}, claim: true},
		{name: "cargo target", cwd: parent, argv: []string{"cargo", "build", "--target-dir", "checkout/output"}, claim: true},
		{name: "cargo environment", cwd: parent, env: []string{"CARGO_TARGET_DIR=checkout/target"}, claim: true},
		{name: "cargo build environment through alias", cwd: parent, env: []string{"CARGO_BUILD_TARGET_DIR=alias/output"}, claim: true},
		{name: "xcode derived data", cwd: parent, argv: []string{"xcodebuild", "-derivedDataPath", "checkout/My Build"}, claim: true},
		{name: "xcode workspace", cwd: parent, argv: []string{"xcodebuild", "-workspace", "checkout/App.xcworkspace"}, claim: true},
		{name: "xcode project", cwd: parent, argv: []string{"xcodebuild", "-project", "checkout/App.xcodeproj"}, claim: true},
		{name: "go directory", cwd: parent, argv: []string{"go", "-C=checkout", "test"}, claim: true},
		{name: "make directory", cwd: parent, argv: []string{"make", "-Ccheckout"}, claim: true},
		{name: "git chained directories", cwd: parent, argv: []string{"git", "-C", parent, "-C", "checkout", "status"}, claim: true},
		{name: "rustc codegen", cwd: parent, argv: []string{"rustc", "-C", "checkout"}},
		{name: "end of options", cwd: parent, argv: []string{"cargo", "--", "--target-dir", "checkout"}},
		{name: "unrelated program", cwd: parent, argv: []string{"echo", "-C", "checkout"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			claim, err := (process{cwd: test.cwd, argv: test.argv, env: test.env}).claims([]string{target})
			if err != nil || claim != test.claim {
				t.Fatalf("claimed=%t want %t, error=%v", claim, test.claim, err)
			}
		})
	}
}

func TestIncompleteMetadataCannotClearClaim(t *testing.T) {
	p := process{cwd: "relative-or-missing", argv: []string{"cargo"}}
	if claim, err := p.claims([]string{"/work/checkout"}); claim || err == nil {
		t.Fatalf("claimed=%t error=%v", claim, err)
	}
	proc := t.TempDir()
	if err := os.WriteFile(filepath.Join(proc, "cmdline"), []byte("cargo\x00"), 0600); err != nil {
		t.Fatal(err)
	}
	if claim, err := ProcFSClaims(proc, "/work", []string{"/work/checkout"}); claim || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unreadable environment: claimed=%t error=%v", claim, err)
	}
	if err := os.WriteFile(filepath.Join(proc, "environ"), []byte("CARGO_TARGET_DIR=checkout/target\x00"), 0600); err != nil {
		t.Fatal(err)
	}
	if claim, err := ProcFSClaims(proc, "/work", []string{"/work/checkout"}); !claim || err != nil {
		t.Fatalf("environment claim: claimed=%t error=%v", claim, err)
	}
	if err := os.WriteFile(filepath.Join(proc, "cmdline"), []byte("cargo\x00--manifest-path"), 0600); err != nil {
		t.Fatal(err)
	}
	if claim, err := ProcFSClaims(proc, "/work", []string{"/work/checkout"}); claim || err == nil {
		t.Fatalf("truncated argv: claimed=%t error=%v", claim, err)
	}
}
