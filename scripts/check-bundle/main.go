// Command check-bundle validates milestone comparison bundles against the
// normative comparison-bundle schema.
//
//	go run ./scripts/check-bundle <bundle.json | directory>
//
// Given a directory, it checks every *.bundle.json beneath it, so a host
// owner can re-verify the bundles kept in a private config repository with the
// same checker that verifies this repository's worked example. A directory
// with no bundles is an error, not a pass: a check that found nothing to
// check has verified nothing.
//
// It exists because PLAN.md's acceptance criteria are stated in terms of what a
// bundle contains, and a bundle nobody mechanically checks is a transcript with
// extra punctuation. Exits 0 when the bundle conforms, 1 when it does not, and 2
// when the bundle could not be read at all -- so a CI step or an acceptance
// script can tell "this run does not qualify" from "the harness is broken".
package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Git-on-my-level/hostctl/internal/schema"
)

// BundleSchemaID is the $id of the normative bundle schema.
const BundleSchemaID = "hostctl/comparison-bundle/1.0"

// CheckBundle validates the bundle at path and returns one message per
// violation. An empty result means the bundle conforms. A returned error means
// the bundle could not be read or the schema could not be loaded, which is not
// the same thing as the bundle being invalid.
func CheckBundle(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read bundle: %w", err)
	}
	validator, err := schema.NewValidator()
	if err != nil {
		return nil, fmt.Errorf("load bundled schemas: %w", err)
	}
	if findings := validator.UnsupportedKeywords(); len(findings) != 0 {
		// Fail closed: if the checker cannot assert every keyword in the
		// bundled schemas, a "valid" verdict would be an unearned one.
		return nil, fmt.Errorf("bundled schemas use keywords the validator cannot assert: %v", findings)
	}
	return validator.ValidateJSON(BundleSchemaID, data), nil
}

// BundlePaths returns the bundles to check for target. A file is returned as
// is. A directory is walked for files named *.bundle.json, skipping .git and
// the .bundle.raw sidecars, whose contents are digested outputs rather than
// bundles. Finding none is an error.
func BundlePaths(target string) ([]string, error) {
	info, err := os.Stat(target)
	if err != nil {
		return nil, fmt.Errorf("read bundle: %w", err)
	}
	if !info.IsDir() {
		return []string{target}, nil
	}
	var paths []string
	err = filepath.WalkDir(target, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if path != target && (entry.Name() == ".git" || strings.HasSuffix(entry.Name(), ".bundle.raw")) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(entry.Name(), ".bundle.json") {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", target, err)
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no *.bundle.json under %s; an empty directory verifies nothing", target)
	}
	sort.Strings(paths)
	return paths, nil
}

func main() {
	os.Exit(run(os.Args[1:]))
}

// run checks every bundle named by args and returns the exit code: 2 when any
// bundle could not be read or the checker could not run, else 1 when any
// bundle does not conform, else 0.
func run(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: check-bundle <bundle.json | directory>")
		return 2
	}
	paths, err := BundlePaths(args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "check-bundle: %v\n", err)
		return 2
	}
	exit := 0
	for _, path := range paths {
		violations, err := CheckBundle(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "check-bundle: %s: %v\n", path, err)
			exit = 2
			continue
		}
		if len(violations) != 0 {
			fmt.Fprintf(os.Stderr, "check-bundle: %s does not conform to %s\n", path, BundleSchemaID)
			for _, violation := range violations {
				fmt.Fprintf(os.Stderr, "  %s\n", violation)
			}
			if exit == 0 {
				exit = 1
			}
			continue
		}
		fmt.Printf("check-bundle: %s conforms to %s\n", path, BundleSchemaID)
	}
	if len(paths) > 1 {
		fmt.Printf("check-bundle: checked %d bundles under %s\n", len(paths), args[0])
	}
	return exit
}
