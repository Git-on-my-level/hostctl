// Package gittool names the single Git executable hostctl trusts for VCS
// capability probes and destructive worktree operations.
package gittool

import "os"

// Path is deliberately absolute. Capability discovery, safety inspection,
// registry enumeration, and removal must not resolve different programs from
// a caller-controlled PATH between their respective checks.
const Path = "/usr/bin/git"

// ReadEnv excludes local graph rewriting from authoritative repository probes.
// Git's ordinary ancestry can be fabricated by replacements or legacy grafts.
func ReadEnv() []string {
	return append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE=/dev/null")
}

func ReadArgs(args ...string) []string {
	return append([]string{"--no-replace-objects", "-c", "advice.graftFileDeprecated=false", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false"}, args...)
}
