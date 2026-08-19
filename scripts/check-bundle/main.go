// Command check-bundle validates a milestone comparison bundle against the
// normative comparison-bundle schema.
//
//	go run ./scripts/check-bundle <bundle.json>
//
// It exists because PLAN.md's acceptance criteria are stated in terms of what a
// bundle contains, and a bundle nobody mechanically checks is a transcript with
// extra punctuation. Exits 0 when the bundle conforms, 1 when it does not, and 2
// when the bundle could not be read at all -- so a CI step or an acceptance
// script can tell "this run does not qualify" from "the harness is broken".
package main

import (
	"fmt"
	"os"

	"hostctl/internal/schema"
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

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: check-bundle <bundle.json>")
		os.Exit(2)
	}
	violations, err := CheckBundle(os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "check-bundle: %v\n", err)
		os.Exit(2)
	}
	if len(violations) != 0 {
		fmt.Fprintf(os.Stderr, "check-bundle: %s does not conform to %s\n", os.Args[1], BundleSchemaID)
		for _, violation := range violations {
			fmt.Fprintf(os.Stderr, "  %s\n", violation)
		}
		os.Exit(1)
	}
	fmt.Printf("check-bundle: %s conforms to %s\n", os.Args[1], BundleSchemaID)
}
