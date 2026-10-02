package darwinapfs

import (
	"context"
	"os"
	"path/filepath"

	"hostctl/internal/config"
	"hostctl/internal/fixtureproof"
	"hostctl/internal/storage/model"
)

// ProbeGeneratedFixtureCredentials runs the same bounded credential gate used
// at apply, without invoking lsof or changing the filesystem. Only the exact
// generated candidate may use the reviewed fixture identities.
func (a *Adapter) ProbeGeneratedFixtureCredentials(ctx context.Context, path string, proofs []config.GeneratedFixtureProof) model.ApplySafety {
	if ctx == nil {
		ctx = context.Background()
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || !generatedArtifactPath(path) {
		return unsafeApply("ignored_content_not_allowlisted", "fixture proofs require an exact generated directory")
	}
	repo := filepath.Dir(path)
	verdict := probeIgnoredDirectoryAllowing(ctx, repo, path, generatedFixtureAllowance(ctx, repo, path, proofs))
	if verdict.Safe {
		verdict.Code, verdict.Detail = "apply_safety_complete", "bounded generated-directory credential scope passed with exact reviewed fixture identities"
	}
	return verdict
}

// ProbeApplySafetyWithGeneratedFixtures preserves every native apply gate and
// permits only reviewed bytes at an exact candidate-relative fixture path.
func (a *Adapter) ProbeApplySafetyWithGeneratedFixtures(ctx context.Context, path string, proofs []config.GeneratedFixtureProof) model.ApplySafety {
	return a.probeApplySafetyContext(ctx, path, proofs)
}

func generatedFixtureAllowance(ctx context.Context, repo, candidate string, proofs []config.GeneratedFixtureProof) ignoredCopyAllowance {
	return func(rel string) bool {
		if len(proofs) == 0 || len(proofs) > fixtureproof.MaxProofs {
			return false
		}
		full := filepath.Join(repo, filepath.FromSlash(rel))
		within, err := filepath.Rel(candidate, full)
		if err != nil {
			return false
		}
		within = filepath.ToSlash(within)
		for _, proof := range proofs {
			if within == proof.Path {
				return fixtureproof.Matches(ctx, candidate, proof)
			}
		}
		return false
	}
}
