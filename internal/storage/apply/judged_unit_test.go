package apply

import (
	"encoding/json"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/schema"
	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
)

func TestExpectedAdministrativeRootRequiresWholeWorktreeAuthorization(t *testing.T) {
	artifact := fixtureArtifact(t)
	artifact.Actions[1].ExpectedAdministrativeRoot = "/var/tmp/repo/.git/worktrees/cache-a"
	artifact = reseal(t, artifact)
	input := fixtureInput()
	if !containsString(codesOf(Validate(artifact, input)), ReasonWorktreeDestroyUnsupported) {
		t.Fatal("bound unit admitted without native authorization")
	}
	input.AllowWorktreeDestroy = true
	if !containsString(codesOf(Validate(artifact, input)), ReasonWorktreeDestroyUnsupported) {
		t.Fatal("bound unit admitted for nonworktree class")
	}
	input.WorktreeClasses = map[string]bool{"cache": true}
	if refusals := Validate(artifact, input); len(refusals) != 0 {
		t.Fatalf("authorized unit refused: %+v", refusals)
	}
}

func TestExpectedAdministrativeRootRejectsMisuse(t *testing.T) {
	for _, kind := range []string{"leaf", "file", "scope", "relative", "unclean", "contained", "filesystem_root"} {
		t.Run(kind, func(t *testing.T) {
			artifact := fixtureArtifact(t)
			index := 1
			if kind == "leaf" {
				index = 0
			}
			action := &artifact.Actions[index]
			action.ExpectedAdministrativeRoot = "/var/tmp/repo/.git/worktrees/cache-a"
			switch kind {
			case "file":
				action.Operation = "remove_file"
			case "scope":
				action.Scope = storageplan.ScopeAdministrative
			case "relative":
				action.ExpectedAdministrativeRoot = "repo/admin"
			case "unclean":
				action.ExpectedAdministrativeRoot += "/../other"
			case "contained":
				action.ExpectedAdministrativeRoot = action.CandidateRoot + "/admin"
			case "filesystem_root":
				action.ExpectedAdministrativeRoot = "/"
			}
			input := fixtureInput()
			input.AllowWorktreeDestroy, input.WorktreeClasses = true, map[string]bool{"cache": true}
			if !containsString(codesOf(Validate(reseal(t, artifact), input)), ReasonMalformedAction) {
				t.Fatal("misused administrative binding admitted")
			}
		})
	}
}

func TestExpectedAdministrativeRootSchemaRequiresDirectoryWithoutScope(t *testing.T) {
	v, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"valid", "file", "scope", "relative"} {
		artifact := fixtureArtifact(t)
		artifact.Actions[1].ExpectedAdministrativeRoot = "/var/tmp/repo/.git/worktrees/cache-a"
		switch kind {
		case "file":
			artifact.Actions[1].Operation = "remove_file"
		case "scope":
			artifact.Actions[1].Scope = storageplan.ScopeAdministrative
		case "relative":
			artifact.Actions[1].ExpectedAdministrativeRoot = "relative"
		}
		encoded, err := json.Marshal(artifact)
		if err != nil {
			t.Fatal(err)
		}
		findings := v.ValidateJSON("hostctl/storage-plan/2.0", encoded)
		if (len(findings) == 0) != (kind == "valid") {
			t.Fatalf("%s schema findings: %v", kind, findings)
		}
	}
}
