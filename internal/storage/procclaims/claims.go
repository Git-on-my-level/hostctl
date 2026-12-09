// Package procclaims detects direct process references and explicit build
// destinations. It never enumerates files inside the candidate.
package procclaims

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type process struct {
	cwd         string
	root        string
	argv        []string
	env         []string
	envRedacted bool
}

func contains(target, path string) bool {
	if target == "" || !filepath.IsAbs(path) {
		return false
	}
	path = filepath.Clean(path)
	return path == target || strings.HasPrefix(path, strings.TrimSuffix(target, "/")+"/")
}

func (p process) claims(target string) (bool, error) {
	if !filepath.IsAbs(p.cwd) {
		return false, errors.New("process working directory is not absolute")
	}
	if contains(target, p.cwd) || contains(target, strings.TrimSuffix(p.cwd, " (deleted)")) {
		return true, nil
	}
	if target != "" {
		for _, value := range p.buildPaths() {
			if contains(target, value) {
				return true, nil
			}
			resolved, err := resolvePath(value)
			if err != nil {
				return false, errors.New("explicit build path could not be resolved")
			}
			if contains(target, resolved) {
				return true, nil
			}
		}
	}
	if p.envRedacted && len(p.argv) > 0 {
		tool := filepath.Base(p.argv[0])
		// The kernel may return argv alone for restricted binaries. Cargo
		// consumes these variables in the tool process, not in its parent.
		if cargoTool(tool) {
			return false, errors.New("Cargo process environment is redacted")
		}
	}
	return false, nil
}

// Resolve explicit paths only, including the existing ancestors of outputs
// that have not been created yet. This handles checkout aliases without
// searching the checkout or interpreting arbitrary positional arguments.
func resolvePath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var suffix []string
	for path != "/" {
		path = strings.TrimRight(path, "/")
		dir, name := filepath.Split(path)
		suffix = append(suffix, name)
		if dir == "" || dir == path {
			break
		}
		path = dir
		resolved, err = filepath.EvalSymlinks(path)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return resolved, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return "", os.ErrNotExist
}

func explicitPath(base, value string) string {
	if filepath.IsAbs(value) {
		return value
	}
	return strings.TrimSuffix(base, "/") + "/" + value
}

// Options are tool-specific: for example, -C is a codegen option in rustc.
var pathOptions = map[string]map[string]bool{
	"cargo":      {"--manifest-path": false, "--target-dir": false},
	"go":         {"-C": true, "-o": false},
	"git":        {"-C": true, "--git-dir": false, "--work-tree": false},
	"make":       {"-C": true, "--directory": true, "-f": false, "--file": false, "--makefile": false},
	"ninja":      {"-C": true, "-f": false},
	"cmake":      {"-S": false, "-B": false, "--build": false, "--install": false},
	"rustc":      {"--out-dir": false, "-o": false},
	"swift":      {"--package-path": true, "--scratch-path": false, "--build-path": false},
	"xcodebuild": {"-derivedDataPath": false, "-project": false, "-workspace": false, "-archivePath": false, "-resultBundlePath": false},
	"gradle":     {"-p": true, "--project-dir": true},
	"bazel":      {"--output_base": false, "--output_user_root": false},
}

func buildTool(argv0 string) string {
	tool := filepath.Base(argv0)
	switch tool {
	case "gmake":
		return "make"
	case "swift-build", "swift-test", "swift-package", "swift-run":
		return "swift"
	case "gradlew":
		return "gradle"
	case "bazelisk":
		return "bazel"
	default:
		return tool
	}
}

func cargoTool(tool string) bool {
	return tool == "cargo" || tool == "rustup" || strings.HasPrefix(tool, "cargo-")
}

func (p process) buildPaths() []string {
	base := p.cwd
	var paths []string
	if len(p.argv) > 0 {
		options := pathOptions[buildTool(p.argv[0])]
		for i := 1; i < len(p.argv); i++ {
			arg := p.argv[i]
			if arg == "--" {
				break
			}
			option, value, attached := strings.Cut(arg, "=")
			if !attached && len(arg) > 2 && arg[0] == '-' && arg[1] != '-' {
				short := arg[:2]
				if _, ok := options[short]; ok {
					option, value, attached = short, arg[2:], true
				}
			}
			changeBase, ok := options[option]
			if !ok {
				continue
			}
			if !attached && i+1 < len(p.argv) {
				i++
				value = p.argv[i]
			}
			if value == "" {
				continue
			}
			path := explicitPath(base, value)
			paths = append(paths, path)
			if changeBase {
				base = path
			}
		}
	}
	for _, entry := range p.env {
		key, value, ok := strings.Cut(entry, "=")
		if ok && value != "" && (key == "CARGO_TARGET_DIR" || key == "CARGO_BUILD_TARGET_DIR") {
			paths = append(paths, explicitPath(p.cwd, value))
		}
	}
	return paths
}

func splitMetadata(data []byte) ([]string, error) {
	if len(data) == 0 {
		return nil, nil
	}
	if data[len(data)-1] != 0 {
		return nil, errors.New("process metadata is missing a terminator")
	}
	return strings.Split(string(data[:len(data)-1]), "\x00"), nil
}

func cargoEnv(data []byte) ([]string, error) {
	var env []string
	for len(data) != 0 {
		entry, rest, ok := bytes.Cut(data, []byte{0})
		if !ok {
			return nil, errors.New("process environment is missing a terminator")
		}
		if bytes.HasPrefix(entry, []byte("CARGO_TARGET_DIR=")) || bytes.HasPrefix(entry, []byte("CARGO_BUILD_TARGET_DIR=")) {
			env = append(env, string(entry))
		}
		data = rest
	}
	return env, nil
}

func metadataError(pid int, err error) error {
	return fmt.Errorf("process %d metadata could not be verified: %w", pid, err)
}
