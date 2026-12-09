package darwinapfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCompactIgnoredListingRetainsCredentialChecksAcrossPatterns(t *testing.T) {
	requireDarwinProbeTools(t)
	for _, pattern := range []string{"*.env\n", ".build/*\n", "*\n", ".build/\n", ".build/**\n", "*\n!.build/\n"} {
		t.Run(pattern, func(t *testing.T) {
			repo := newGitProbeFixture(t, ".build/plain.txt", "synthetic fixture", pattern)
			nested := filepath.Join(repo, ".build", "nested")
			if err := os.MkdirAll(nested, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(nested, ".env"), []byte("synthetic marker only"), 0600); err != nil {
				t.Fatal(err)
			}
			runner := ExecApplyProbeRunner{}
			a := newQuiet()
			a.ApplyRunner = applyRunnerFunc(func(ctx context.Context, name string, args ...string) (ApplyProbeOutput, error) {
				if name == lsofPath {
					return ApplyProbeOutput{ExitCode: 1}, errors.New("no handles")
				}
				return runner.Run(ctx, name, args...)
			})
			verdict := a.ProbeApplySafety(filepath.Join(repo, ".build"))
			if verdict.Safe || verdict.Code != "ignored_credential_marker" {
				t.Fatalf("marker not refused: %+v", verdict)
			}
		})
	}
}
