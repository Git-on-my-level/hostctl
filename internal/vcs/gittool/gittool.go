// Package gittool names the single Git executable hostctl trusts for VCS
// capability probes and destructive worktree operations.
package gittool

// Path is deliberately absolute. Capability discovery, safety inspection,
// registry enumeration, and removal must not resolve different programs from
// a caller-controlled PATH between their respective checks.
const Path = "/usr/bin/git"
