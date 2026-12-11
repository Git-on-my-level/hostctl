// Command bundle records a milestone comparison bundle from a recipe.
//
//	go run ./scripts/bundle record --recipe <recipe.json> --out <bundle.json>
//
// It is the external harness PLAN.md M1 requires: "only the external harness
// writes comparison bundles or plan files". The tool being compared must not be
// the tool that records the comparison, so this lives in scripts/ and the
// hostctl binary is held to not linking internal/comparison at all.
//
// Exit codes are three-way on purpose, because "the run says no" and "the
// harness broke" are different facts and an acceptance script must not confuse
// them:
//
//	0  a complete bundle was recorded
//	1  a bundle was written but is not acceptance evidence (window discarded,
//	   or complete = false)
//	2  the harness itself failed and no bundle could be produced
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/comparison"
	"github.com/Git-on-my-level/hostctl/internal/comparison/incumbent"
)

const (
	exitComplete    = 0
	exitNotEvidence = 1
	exitHarness     = 2
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 || args[0] != "record" {
		fmt.Fprintln(os.Stderr, "usage: bundle record --recipe <recipe.json> --out <bundle.json>")
		return exitHarness
	}
	flags := flag.NewFlagSet("bundle record", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	recipePath := flags.String("recipe", "", "path to the comparison recipe, committed before the run")
	outPath := flags.String("out", "", "path to write the bundle to")
	if err := flags.Parse(args[1:]); err != nil {
		return exitHarness
	}
	if *recipePath == "" || *outPath == "" {
		fmt.Fprintln(os.Stderr, "bundle: --recipe and --out are both required")
		return exitHarness
	}

	recipe, err := comparison.LoadRecipe(*recipePath, incumbent.Parsers())
	if err != nil {
		fmt.Fprintf(os.Stderr, "bundle: %v\n", err)
		return exitHarness
	}

	absoluteOut, err := filepath.Abs(*outPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bundle: resolve --out: %v\n", err)
		return exitHarness
	}
	rawDir := strings.TrimSuffix(absoluteOut, ".json") + ".raw"

	file, err := os.Create(absoluteOut)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bundle: create %s: %v\n", absoluteOut, err)
		return exitHarness
	}
	defer file.Close()

	recorder := &comparison.Recorder{
		Recipe:         recipe,
		Now:            func() time.Time { return time.Now().UTC() },
		Run:            comparison.ExecRunner,
		RawDir:         rawDir,
		RawDirName:     filepath.Base(rawDir),
		ParseIncumbent: incumbent.Parse,
		ParseFreeBytes: incumbent.ParseFreeBytes,
		Progress:       os.Stderr,
	}

	bundle, recordErr := recorder.Record(file)
	if closeErr := file.Close(); closeErr != nil && recordErr == nil {
		fmt.Fprintf(os.Stderr, "bundle: close %s: %v\n", absoluteOut, closeErr)
		return exitHarness
	}

	switch {
	case recordErr == nil, errors.Is(recordErr, comparison.ErrWindowDiscarded):
		summarize(bundle, absoluteOut, rawDir)
	default:
		fmt.Fprintf(os.Stderr, "bundle: %v\n", recordErr)
		return exitHarness
	}

	if errors.Is(recordErr, comparison.ErrWindowDiscarded) {
		fmt.Fprintf(os.Stderr, "\nbundle: %v\n", recordErr)
		return exitNotEvidence
	}
	if !bundle.Complete {
		fmt.Fprintln(os.Stderr, "\nbundle: complete = false; this bundle records what happened but is not acceptance evidence")
		return exitNotEvidence
	}
	return exitComplete
}

// summarize prints one line per compared field. It is deliberately the same
// information the bundle carries, in the same words: a summary that says more
// than the bundle would be a claim nobody can check later.
func summarize(bundle comparison.Bundle, outPath, rawDir string) {
	fmt.Fprintf(os.Stderr, "\nbundle written to %s (raw output in %s/)\n", outPath, rawDir)
	fmt.Fprintf(os.Stderr, "milestone %s on %s, %d commands, complete=%t\n",
		bundle.Milestone, bundle.HostID, len(bundle.Commands), bundle.Complete)
	width := 0
	for _, field := range bundle.Comparison {
		if len(field.Field) > width {
			width = len(field.Field)
		}
	}
	for _, field := range bundle.Comparison {
		fmt.Fprintf(os.Stderr, "  %-*s  %-22s %s\n", width, field.Field, field.Finding, firstLine(field.Evidence))
	}
	for _, note := range bundle.Notes {
		fmt.Fprintf(os.Stderr, "  note: %s\n", note)
	}
}

func firstLine(text string) string {
	if index := strings.IndexByte(text, '\n'); index >= 0 {
		return text[:index]
	}
	return text
}
