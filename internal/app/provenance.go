package app

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"runtime/debug"
)

// Release builds set these explicitly because they disable automatic VCS stamps.
var BuildRevision = ""
var BuildModified = ""

const artifactHashLimit = 64 << 20

type buildProvenance struct {
	Revision           *string `json:"revision"`
	Modified           *bool   `json:"modified"`
	Source             string  `json:"source"`
	ArtifactPath       string  `json:"artifact_path"`
	ArtifactSHA256     *string `json:"artifact_sha256"`
	ArtifactAssurance  string  `json:"artifact_assurance"`
	ArtifactConstraint string  `json:"artifact_constraint"`
}

// buildSource reports the compiled-in revision without touching any file.
func buildSource() buildProvenance {
	revision, modified, source := BuildRevision, BuildModified, "unknown"
	if revision != "" {
		source = "release_linker"
	} else if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				revision = setting.Value
			case "vcs.modified":
				modified = setting.Value
			}
		}
		if revision != "" {
			source = "go_build_info"
		}
	}
	p := buildProvenance{Source: source, ArtifactAssurance: "unavailable"}
	if revision != "" {
		p.Revision = &revision
	}
	if modified == "true" || modified == "false" {
		value := modified == "true"
		p.Modified = &value
	}
	return p
}

func provenance() buildProvenance {
	p := buildSource()
	path, err := os.Executable()
	if err != nil {
		p.ArtifactConstraint = "executable_path_unavailable"
		return p
	}
	p.ArtifactPath = path
	p.ArtifactSHA256, p.ArtifactConstraint = hashArtifact(path)
	if p.ArtifactSHA256 != nil {
		p.ArtifactAssurance = "file_at_executable_path"
	}
	return p
}

func hashArtifact(path string) (*string, string) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "artifact_unreadable"
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() {
		return nil, "artifact_not_regular"
	}
	if before.Size() > artifactHashLimit {
		return nil, "artifact_exceeds_64_mib_hash_budget"
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, artifactHashLimit+1))
	if err != nil {
		return nil, "artifact_read_failed"
	}
	after, err := f.Stat()
	if err != nil || n != before.Size() || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return nil, "artifact_changed_during_read"
	}
	digest := fmt.Sprintf("sha256:%x", h.Sum(nil))
	return &digest, "file_observation_only_not_loaded_memory_or_signature_verification"
}
