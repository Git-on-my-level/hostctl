package config

import (
	"fmt"

	"github.com/Git-on-my-level/hostctl/internal/fixtureproof"
)

func validateGeneratedFixtureProofs(c *diagnosticCollector, classPath string, class map[string]any) {
	raw, present := class["generated_fixture_proofs"]
	if !present {
		return
	}
	path := classPath + "/generated_fixture_proofs"
	proofs, ok := raw.([]any)
	if !ok {
		c.add("config_type_invalid", "generated_fixture_proofs must be an array", path, nil)
		return
	}
	if len(proofs) == 0 || len(proofs) > fixtureproof.MaxProofs {
		c.add("config_value_out_of_range", "generated_fixture_proofs must contain 1 to 32 exact public fixture proofs", path, nil)
	}
	seen := map[string]bool{}
	for i, rawProof := range proofs {
		itemPath := fmt.Sprintf("%s/%d", path, i)
		proof, ok := rawProof.(map[string]any)
		if !ok {
			c.add("config_type_invalid", "fixture proof must be an object", itemPath, nil)
			continue
		}
		requireKeys(c, proof, itemPath, "path", "sha256")
		rejectUnknown(c, proof, itemPath, "path", "sha256")
		checkStrings(c, proof, itemPath, "path", "sha256")
		if value, ok := proof["path"].(string); ok {
			if !fixtureproof.ValidPath(value) || seen[value] {
				c.add("config_value_invalid", "fixture path must be unique and exact, below a package directory, without dot segments or globs", itemPath+"/path", nil)
			}
			seen[value] = true
		}
		if value, ok := proof["sha256"].(string); ok && !fixtureproof.ValidSHA256(value) {
			c.add("config_value_invalid", "fixture sha256 must be sha256: followed by 64 lowercase hex digits", itemPath+"/sha256", nil)
		}
	}
}
