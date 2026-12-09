package darwinapfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"hostctl/internal/boundedexec"
	"hostctl/internal/boundedfs"
	"hostctl/internal/config"
	"hostctl/internal/contract"
	"hostctl/internal/storage/model"
	"hostctl/internal/vcs"
	vcsgit "hostctl/internal/vcs/git"
	"hostctl/internal/vcs/gittool"
)

const (
	lsofPath = "/usr/sbin/lsof"
	gitPath  = gittool.Path
)

// ApplyProbeOutput preserves stdout, stderr, and process status separately.
// Safety probes must reject ambiguous output; exec.Cmd.Output alone cannot
// distinguish a clean "nothing found" exit from a diagnostic on stderr.
type ApplyProbeOutput struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

type ApplyProbeRunner interface {
	Run(context.Context, string, ...string) (ApplyProbeOutput, error)
}

type ExecApplyProbeRunner struct{}

func (ExecApplyProbeRunner) Run(ctx context.Context, name string, args ...string) (ApplyProbeOutput, error) {
	environment := os.Environ()
	if name == gitPath {
		environment = append(environment, "GIT_OPTIONAL_LOCKS=0")
	}
	stdout, stderr, err := boundedexec.RunSeparate(ctx, "", environment, 0, boundedexec.MaxOutput, name, args...)
	result := ApplyProbeOutput{Stdout: stdout, Stderr: stderr, ExitCode: 0}
	if err == nil {
		return result, nil
	}
	result.ExitCode = -1
	var exitErr interface{ ExitCode() int }
	if errors.As(err, &exitErr) {
		result.ExitCode = exitErr.ExitCode()
	}
	return result, err
}

var generatedArtifactComponents = map[string]string{
	".build":                          "SwiftPM build products",
	".dart_tool":                      "Dart tool state and build products",
	"DerivedData":                     "Xcode derived build products",
	"Pods":                            "CocoaPods installed dependencies",
	"build":                           "language and application build products",
	"node_modules":                    "package-manager installed dependencies",
	"target":                          "Cargo and Maven build products",
	".venv":                           "Python virtualenv",
	"venv":                            "Python virtualenv",
	".openapi-venv":                   "Python OpenAPI virtualenv",
	"__pycache__":                     "Python bytecode cache",
	".pytest_cache":                   "pytest cache",
	".ruff_cache":                     "Ruff cache",
	"fast-dev-bundles":                "local fast-development bundle stamps",
	"local-signing":                   "local development signing metadata",
	".flutter-plugins-dependencies":   "Flutter generated plugin metadata",
	"GeneratedPluginRegistrant.java":  "Flutter generated plugin registrant",
	"_temp":                           "test capture and fixture scratch",
	".harness":                        "local test-harness output",
	"PR_BODY.md":                      "generated pull-request body",
	"pr-body.md":                      "generated pull-request body",
	".next":                           "Next.js build output",
	"BUILD_ID":                        "Next.js build identity stamp",
	"dist":                            "JavaScript and Python distribution build output",
	"Generated.xcconfig":              "Flutter generated Xcode configuration",
	"flutter_export_environment.sh":   "Flutter generated build environment",
	"GeneratedPluginRegistrant.h":     "Flutter generated plugin registrant",
	"GeneratedPluginRegistrant.m":     "Flutter generated plugin registrant",
	"GeneratedPluginRegistrant.swift": "Flutter generated plugin registrant",
	"generated_plugin_registrant.cc":  "Flutter generated plugin registrant",
	"generated_plugin_registrant.h":   "Flutter generated plugin registrant",
	"generated_plugins.cmake":         "Flutter generated plugin build list",
	".pr-body.md":                     "generated pull-request body",
	"firebase-debug.log":              "Firebase CLI log",
	"firestore-debug.log":             "Firebase emulator log",
	"database-debug.log":              "Firebase emulator log",
	"pubsub-debug.log":                "Firebase emulator log",
	"ui-debug.log":                    "Firebase emulator log",
}

// generatedArtifactSuffixes name generated files by extension.
var generatedArtifactSuffixes = map[string]string{
	".tsbuildinfo": "TypeScript incremental build state",
}

// generatedArtifactChildren are names that are generated only beneath a
// specific parent: Flutter's per-platform ephemeral trees and the iOS/macOS
// plugin symlink farm. Elsewhere the same name proves nothing.
var generatedArtifactChildren = map[string]map[string]string{
	"ephemeral":    {"Flutter": "Flutter ephemeral platform build state", "flutter": "Flutter ephemeral platform build state"},
	".symlinks":    {"ios": "Flutter iOS plugin symlinks", "macos": "Flutter macOS plugin symlinks"},
	"artifacts":    {"swift-build": "Swift build artifact cache"},
	"repositories": {"swift-build": "Swift package checkout cache"},
}

// androidLocalPropertyKeys are the keys Android Studio and Flutter write into
// local.properties. The file is also where projects keep API keys, so it is
// accepted as generated only when every key is one of these.
var androidLocalPropertyKeys = map[string]struct{}{
	"sdk.dir": {}, "ndk.dir": {}, "cmake.dir": {}, "flutter.sdk": {}, "flutter.buildMode": {},
	"flutter.versionName": {}, "flutter.versionCode": {}, "flutter.minSdkVersion": {},
	"flutter.targetSdkVersion": {}, "flutter.compileSdkVersion": {},
}

var credentialMarkerNames = map[string]struct{}{
	"service-account": {}, "service_account": {}, "service-account.json": {}, "service_account.json": {}, "service-accounts.json": {}, "service_accounts.json": {}, "service-account.yaml": {}, "service_account.yaml": {}, "service-account.key": {},
	".aws": {}, ".docker": {}, ".env": {}, ".envrc": {}, ".gnupg": {}, ".kube": {}, ".netrc": {}, ".npmrc": {}, ".pypirc": {}, ".ssh": {},
	"application_default_credentials.json": {}, "auth.json": {}, "key.properties": {}, "credentials": {}, "credentials.json": {}, "google-services.json": {}, "googleservice-info.plist": {}, "id_ed25519": {}, "id_rsa": {}, "secrets": {}, "secrets.json": {},
}

var credentialMarkerSuffixes = []string{".jks", ".key", ".keystore", ".p12", ".pem", ".pfx"}

func (a *Adapter) probeContext() (context.Context, context.CancelFunc) {
	timeout := a.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return context.WithTimeout(context.Background(), timeout)
}

// openHandleContext gives a directory-scope lsof walk a longer deadline than a
// point probe. `lsof +D` stats every entry of the subtree, so its runtime
// scales with the tree being reclaimed — and the biggest trees, the ones
// reclaim exists for, are exactly the ones a 5-second deadline times out on.
// The probe still fails closed on the deadline; nothing is removed on timeout.
func (a *Adapter) openHandleContext(directory bool) (context.Context, context.CancelFunc) {
	if !directory {
		return a.probeContext()
	}
	timeout := a.DirectoryProbeTimeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	return context.WithTimeout(context.Background(), timeout)
}

type applyToolState struct {
	status     string
	executable bool
	probeState string
	reason     string
	evidence   string
}

var errApplyToolProbePartial = errors.New("apply tool probe partial")

// ExecutableToolProbe proves path is a regular executable file this process
// may execute, without running it.
func ExecutableToolProbe(ctx context.Context, path string) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s is not a regular executable", path)
	}
	return syscall.Access(path, 1)
}

func (a *Adapter) probeApplyTools() applyToolState {
	if a.ApplyRunner == nil || a.ApplyToolProbe == nil {
		return applyToolState{status: "unavailable", probeState: "failed", reason: "apply_probe_runner_unavailable", evidence: "darwin-apply-tool-path-probe@1:runner-missing"}
	}
	checks := []struct {
		name string
		path string
	}{
		{name: "lsof", path: lsofPath},
		{name: "system_git", path: gitPath},
	}
	for _, check := range checks {
		ctx, cancel := a.probeContext()
		err := a.ApplyToolProbe(ctx, check.path)
		ctxErr := ctx.Err()
		cancel()
		if ctxErr != nil {
			return applyToolState{status: "degraded", executable: true, probeState: "timeout", reason: check.name + "_probe_timeout", evidence: "darwin-apply-tool-path-probe@1:" + check.name + "-timeout"}
		}
		if err != nil {
			if errors.Is(err, errApplyToolProbePartial) {
				return applyToolState{status: "degraded", executable: true, probeState: "partial", reason: check.name + "_path_probe_ambiguous", evidence: "darwin-apply-tool-path-probe@1:" + check.name + "-ambiguous"}
			}
			reason := check.name + "_probe_failed"
			if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
				reason = check.name + "_missing"
			} else if permissionDiagnostic(nil, err) {
				reason = check.name + "_permission_denied"
			}
			return applyToolState{status: "unavailable", probeState: "failed", reason: reason, evidence: "darwin-apply-tool-path-probe@1:" + reason}
		}
	}
	return applyToolState{status: "supported", executable: true, probeState: "complete", evidence: "darwin-apply-tool-path-probe@2:lsof+system-git+path-resolved-git"}
}

func (a *Adapter) worktreeReclaimCapability(now time.Time) contract.Capability {
	capability := a.applyCapability(now)
	for name, value := range WorktreeReclaimConstraints() {
		capability.Constraints[name] = value
	}
	return capability
}

// WorktreeReclaimConstraints describes the destroy-scope gates this package
// implements on top of the platform open-handle probe. Every gate it names is
// Git, filesystem, and claims logic with no platform dependency, so an adapter
// that reuses those gates through OpenHandleProbe reports the same constraints.
// The evidence identifiers keep their historical darwin- prefix: they name the
// implementation, which is shared, not the platform that runs it.
func WorktreeReclaimConstraints() map[string]contract.Constraint {
	constraints := map[string]contract.Constraint{}
	constraints["registered_worktree_probe"] = constraint(map[string]any{
		"mechanism":    "git_worktree_list_porcelain_exact_path",
		"failure_mode": "closed",
	}, "implementation", "darwin-git-worktree-registry@1", "guarantee")
	constraints["worktree_state_apply_recheck"] = constraint(map[string]any{
		"facts":        []string{"tracked_changes", "untracked_content", "paused_operation", "worktree_private_refs"},
		"failure_mode": "closed",
	}, "implementation", "darwin-git-worktree-apply-recheck@1", "guarantee")
	constraints["active_claim_apply_recheck"] = constraint(map[string]any{
		"protocol":              "claims-v1",
		"read_scope":            "per_candidate_and_again_after_salvage_before_mutation",
		"admission":             "fresh_covering_unclaimed_answer",
		"coordination_required": false,
		"failure_mode":          "closed",
	}, "implementation", "hostctl-claims-apply-recheck@3", "guarantee")
	constraints["reclaim_recoverability"] = constraint(map[string]any{
		"delivered_removal":      "live_delivery_proof_verified_permanent_HEAD_pin_native_HEAD_lock_non_force_git_remove",
		"artifact_recovery":      "verified_bundle_rooted_inode_archive_before_non_force_removal",
		"final_local_gates":      "ignored_content_credentials_handles_cwd_after_archival_and_fsync_no_following_remote_IO",
		"merged_PR_preservation": "exact_recorded_advertised_PR_head_verified_repository_number_and_HEAD_in_pin_reflog",
		"unique_recovery":        "complete_registered_recovery_worktree_same_filesystem_or_keep_in_place",
		"force_removal":          false,
		"writer_exclusion":       "detached_HEAD_update_lock_only_native_status_check_is_not_a_filesystem_transaction",
		"disk_bytes_reclaimed":   "deleted_content_less_retained_archive_bytes_relocation_zero",
		"retention":              "pins_and_recovery_protected_from_automatic_deletion",
		"failure_mode":           "closed_or_reported_native_mutation_uncertainty",
	}, "implementation", "hostctl-pinned-nonforce-reclaim@3", "guarantee")

	constraints["ignored_copies_of_primary"] = constraint(map[string]any{
		"opt_in":          "destroy.ignored_copies_of: primary_worktree",
		"reference":       "verified_primary_checkout_of_the_shared_repository",
		"regular_files":   "sha256_equal_at_same_relative_path_max_256_MiB_context_bounded_streaming",
		"reference_paths": "descriptor_rooted_no_symlink_components_outside_candidate",
		"stability":       "paired_final_descriptor_and_path_identity_size_mode_mtime_ctime_rechecks",
		"symlinks":        "stable_resolved_target_outside_candidate_and_administration",
		"directories":     "never_waived",
		"missing_primary": "waives_nothing",
		"failure_mode":    "closed",
	}, "implementation", "darwin-ignored-copies-of-primary@2", "guarantee")
	constraints["ignored_salvage"] = constraint(map[string]any{
		"opt_in":              "destroy.salvage_ignored_with_patch_salvage",
		"default_max_bytes":   256 << 20,
		"max_bytes_parameter": "destroy.salvage_ignored_max_bytes",
		"byte_accounting":     "native_st_blocks_times_512_aggregate_stable_allocation_and_link_count",
		"content":             "non_generated_single_link_non_sparse_regular_ignored_files_no_symlink_components",
		"credentials":         "never_archived_primary_copy_proof_or_explicit_ephemeral_disposal",
		"publication":         "private_salvage_bundle_fsync_atomic_publication_sha256_readback",
		"final_gate":          "fresh_ignored_selection_then_published_ignored_size_sha256_and_root_bundle_identity_reverification_immediately_before_removal",
		"failure_mode":        "closed",
	}, "implementation", "hostctl-ignored-salvage@3", "guarantee")
	constraints["ignored_disposal"] = constraint(map[string]any{
		"opt_in":        "destroy.ignored_disposal: credentials_and_symlinks",
		"scope":         "whole_worktree_all_roots_explicitly_ephemeral",
		"content":       "ignored_credential_marker_regular_files_and_ignored_symlinks",
		"inspection":    "descriptor_rooted_stable_metadata_only_no_payload_read_no_link_follow",
		"salvage":       "disposable_entries_never_archived_whole_tree_recovery_kept_in_place",
		"counts":        "inspected_entries_in_existing_required_ignored_probe_scopes_after_successful_removal",
		"special_files": "refused",
		"failure_mode":  "closed",
	}, "implementation", "hostctl-ignored-disposal@1", "guarantee")
	constraints["judgment_admission"] = constraint(map[string]any{"protocol": "judgment-v1", "remote_verification": "external_publisher", "local_state_binding": "HEAD_status_inode_mtime", "removal": "git_worktree_remove_without_force", "non_vcs_gates": "mandatory"}, "implementation", "hostctl-judgment-v1", "guarantee")
	return constraints
}

func (a *Adapter) applyCapability(now time.Time) contract.Capability {
	probed := now.UTC().Format(time.RFC3339)
	valid := now.Add(30 * time.Second).UTC().Format(time.RFC3339)
	state := a.probeApplyTools()
	constraints := applyBaselineConstraints()
	constraints["apply_probe_tools"] = constraint([]string{"/usr/sbin/lsof", "/usr/bin/git"}, "probe", state.evidence, "direct")
	// With no target the process-claim source verifies its mechanism: the
	// table lists this process and this process's metadata is readable. Another
	// process's state at this instant is not a capability; the per-candidate
	// gate refuses for it at apply time.
	if state.status == "supported" && a.processClaims != nil {
		ctx, cancel := a.probeContext()
		_, err := a.processClaims(ctx, "")
		timedOut := ctx.Err() != nil
		cancel()
		if timedOut || err != nil {
			state.status, state.executable = "unavailable", false
			state.probeState, state.reason = "failed", "process_metadata_incomplete"
			if timedOut {
				state.probeState, state.reason = "timeout", "process_metadata_timeout"
			}
			state.evidence = "darwin-native-process-claims@1"
			constraints["open_handle_probe"] = contract.Constraint{Value: nil, Basis: "unknown", EvidenceKind: "unknown"}
		}
	}
	if state.status != "supported" {
		constraints["availability_reason"] = constraint(state.reason, "probe", state.evidence, "direct")
	}
	return contract.Capability{Status: state.status, Executable: state.executable, Constraints: constraints, ProbedAt: probed, ValidUntil: valid, ProbeState: state.probeState}
}

func applyBaselineConstraints() map[string]contract.Constraint {
	impl := func(value any, evidence string) contract.Constraint {
		return constraint(value, "implementation", evidence, "guarantee")
	}
	constraints := map[string]contract.Constraint{
		"target_identity":     impl("lstat_device_inode", "darwin-apfs-target-identity@2"),
		"filesystem_boundary": impl("lstat_device", "darwin-apfs-filesystem-boundary@2"),
		"open_handle_probe": impl(map[string]any{
			"mechanism":       "lsof_exact_or_recursive_plus_own_user_native_cwd_argv_build_env",
			"file_scope":      "exact_path",
			"directory_scope": "whole_subtree",
			"failure_mode":    "closed",
		}, "darwin-lsof-open-handle@2"),
		"reclaim_recoverability": impl("unlink_no_rollback", "darwin-unlink@1"),
		"lock_coverage":          impl("exclusive_preprovisioned_nonblocking_class_lock", "hostctl-storage-exclusive-flock@1"),
	}
	for name, value := range GitContentProbeConstraints() {
		constraints[name] = value
	}
	return constraints
}

// GitContentProbeConstraints describes the platform-neutral tracked- and
// ignored-content apply gates. See WorktreeReclaimConstraints for why the
// evidence identifiers keep their darwin- prefix.
func GitContentProbeConstraints() map[string]contract.Constraint {
	impl := func(value any, evidence string) contract.Constraint {
		return constraint(value, "implementation", evidence, "guarantee")
	}
	return map[string]contract.Constraint{
		"tracked_content_probe": impl(map[string]any{
			"mechanism":    "git_ls-files_literal_pathspec_nul",
			"scope":        "exact_path_or_whole_subtree",
			"failure_mode": "closed",
		}, "darwin-git-tracked-content@1"),
		"ignored_content_probe": impl(map[string]any{
			"mechanism":                "generated_directory_empty_tracked_and_unignored_sets_plus_shallow_credential_probe_otherwise_compact_ignored_listing",
			"scope":                    "exact_path_or_whole_subtree",
			"allowlist":                "darwin-generated-artifacts@6",
			"credential_scope":         "generated_root_and_direct_child_entries",
			"credential_max_depth":     2,
			"compiled_bundles":         "contents_exempt_under_build_roots",
			"generated_fixture_proofs": "exact_candidate_relative_path_sha256_regular_file_max_64_KiB_no_symlink_components",
			"failure_mode":             "closed",
		}, "darwin-git-ignored-content@9"),
	}
}

// ProbeApplySafety runs every destructive gate over path itself. It returns on
// the first blocker, but no failure is interpreted as absence: timeout,
// permission denial, malformed output, a missing tool, and filesystem races all
// produce distinct closed verdicts.
func (a *Adapter) ProbeApplySafety(path string) model.ApplySafety {
	return a.ProbeApplySafetyContext(context.Background(), path)
}

func (a *Adapter) ProbeApplySafetyContext(parent context.Context, path string) model.ApplySafety {
	return a.probeApplySafetyContext(parent, path, nil)
}

func (a *Adapter) probeApplySafetyContext(parent context.Context, path string, proofs []config.GeneratedFixtureProof) model.ApplySafety {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return unsafeApply("apply_probe_timeout", "apply safety evaluation did not start before its deadline")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return unsafeApply("apply_probe_lstat_failed", fmt.Sprintf("exact target could not be examined: %v", err))
	}
	if len(proofs) != 0 && (!info.IsDir() || !generatedArtifactPath(path)) {
		return unsafeApply("ignored_content_not_allowlisted", "fixture proofs require an exact generated directory")
	}
	if verdict := a.probeOpenHandlesContext(ctx, path, info.IsDir()); !verdict.Safe {
		return verdict
	}
	if info.IsDir() {
		linked, err := vcs.IsLinkedWorktreeContext(ctx, path)
		if err != nil {
			return unsafeApply("apply_probe_lstat_failed", fmt.Sprintf("linked-worktree marker could not be examined: %v", err))
		}
		if linked {
			registered, err := vcs.IsRegisteredLinkedContext(ctx, path)
			if err != nil {
				return unsafeApply("worktree_registry_indeterminate", fmt.Sprintf("git worktree registry could not be examined: %v", err))
			}
			if !registered {
				return unsafeApply("worktree_unregistered", "a worktree-shaped directory the registry does not claim cannot be destroyed")
			}
			admin, err := vcs.AdminDirContext(ctx, path)
			if err != nil {
				return unsafeApply("worktree_registry_indeterminate", fmt.Sprintf("worktree admin dir could not be examined: %v", err))
			}
			if verdict := a.probeOpenHandlesContext(ctx, admin, true); !verdict.Safe {
				return verdict
			}
			registration, registrationAnswer := vcsgit.RegisteredContext(ctx, path)
			if registrationAnswer.Verdict == vcsgit.Indeterminate {
				return unsafeApply("vcs_clean_recheck_indeterminate", "apply-time worktree registration could not be proved: "+registrationAnswer.Reason)
			}
			if registrationAnswer.Verdict != vcsgit.Yes {
				return unsafeApply("vcs_clean_recheck_failed", "apply-time worktree registration did not pass: "+registrationAnswer.Reason)
			}
			clean := vcsgit.CleanContext(ctx, path, registration, true)
			if clean.Verdict == vcsgit.Indeterminate {
				return unsafeApply("vcs_clean_recheck_indeterminate", "apply-time worktree state could not be proved clean: "+clean.Reason)
			}
			if clean.Verdict != vcsgit.Yes {
				return unsafeApply("vcs_clean_recheck_failed", "apply-time worktree state did not pass vcs_clean: "+clean.Reason)
			}
			ignored, verdict := a.gitPathsContext(ctx, path, ".", "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
			if !verdict.Safe {
				return verdict
			}
			for _, ignoredRel := range ignored {
				if verdict := probeIgnoredEntryContext(ctx, path, ignoredRel); !verdict.Safe {
					return verdict
				}
			}
			return model.ApplySafety{Safe: true, Code: "apply_safety_worktree_destroy", Detail: "open-handle probes over the worktree and its administrative directory completed; git proved a registered linked worktree with no tracked changes, untracked content, paused operation, or non-allowlisted ignored content"}
		}
	}
	repo, verdict := a.gitRepositoryContext(ctx, path, info.IsDir())
	if !verdict.Safe {
		// git exit 128 from an unparsable enclosing gitfile retains the path.
		// A swift-build cache is regenerable by name, so that one failure may
		// reclaim the cache after the existing shallow credential probe. Any
		// other path, and any other git failure, still retains.
		if info.IsDir() && swiftBuildCache(path) && gitExit128Failure(verdict) {
			if cred := probeIgnoredDirectoryContext(ctx, filepath.Dir(filepath.Dir(path)), path); !cred.Safe {
				return cred
			}
			return model.ApplySafety{Safe: true, Code: "generated_cache_git_unreadable", Detail: "git exit 128 on a swift-build cache; shallow credential probe clear"}
		}
		return verdict
	}
	if repo == "" {
		if len(proofs) != 0 {
			if verdict := a.ProbeGeneratedFixtureCredentials(ctx, path, proofs); !verdict.Safe {
				return verdict
			}
		}
		return model.ApplySafety{Safe: true, Code: "apply_safety_complete", Detail: "open-handle probe completed and git proved the exact target is outside a repository"}
	}
	rel, err := filepath.Rel(repo, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return unsafeApply("git_target_scope_ambiguous", "git repository root did not contain the exact target")
	}
	if rel == "." {
		// The target being a repository root is not ambiguity; it is a whole
		// repository, which tree reclaim never destroys. Say that, so a reviewer
		// reads "this needs a destroy-scoped class" instead of hunting for a
		// path mismatch that does not exist.
		return unsafeApply("git_repository_root_target", "the exact target is itself a git repository root; reclaiming a whole repository requires a destroy-scoped worktree class")
	}
	tracked, verdict := a.gitPathsContext(ctx, repo, rel, "ls-files", "-z", "--", rel)
	if !verdict.Safe {
		return verdict
	}
	if len(tracked) != 0 {
		return unsafeApply("tracked_content_present", "git reported tracked content at or below the exact target")
	}
	// For a generated directory, prove the absence of tracked and unignored
	// content without serializing every ignored leaf. Git's `--directory`
	// compact listing is not used: a nested ignored prefix such as
	// `.build/arm64-apple-macosx/debug` can fail closed with "directory entry
	// not superset of prefix". Credential inspection is shallow and bounded.
	// Broader parents use compact ignored entries to establish the allowlist.
	if info.IsDir() && generatedArtifactPath(rel) {
		if verdict := probeIgnoredEntryAllowing(ctx, repo, rel, generatedFixtureAllowance(ctx, repo, path, proofs)); !verdict.Safe {
			return verdict
		}
		unignored, verdict := a.gitPathsContext(ctx, repo, rel, "ls-files", "-z", "--others", "--exclude-standard", "--", rel)
		if !verdict.Safe {
			return verdict
		}
		if len(unignored) != 0 {
			return unsafeApply("ignored_content_not_allowlisted", "the generated directory contains unignored content")
		}
		return model.ApplySafety{Safe: true, Code: "apply_safety_complete", Detail: "open handles, empty tracked and unignored sets, and bounded shallow generated-directory credential probe verified the exact target"}
	}
	ignored, verdict := a.gitPathsContext(ctx, repo, rel, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory", "--", rel)
	if !verdict.Safe {
		return verdict
	}
	for _, ignoredRel := range ignored {
		if !withinLiteralPath(rel, ignoredRel) {
			return unsafeApply("git_ignored_scope_ambiguous", "git returned an ignored path outside the exact target")
		}
		if verdict := probeIgnoredEntryContext(ctx, repo, ignoredRel); !verdict.Safe {
			return verdict
		}
	}
	return model.ApplySafety{Safe: true, Code: "apply_safety_complete", Detail: "open handles, tracked content, ignored allowlist, and credential probes completed for the exact target"}
}

// ProbeLeftoverWorktreeApplySafety is the unregistered leftover path: a
// gitdir file the live registry does not claim, with no origin-sync and no
// git worktree remove. Open handles still skip.
func (a *Adapter) ProbeLeftoverWorktreeApplySafety(path string) model.ApplySafety {
	return a.ProbeLeftoverWorktreeApplySafetyContext(context.Background(), path)
}

func (a *Adapter) ProbeLeftoverWorktreeApplySafetyContext(parent context.Context, path string) model.ApplySafety {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return unsafeApply("leftover_probe_timeout", "leftover safety evaluation did not start before its deadline")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return unsafeApply("leftover_probe_lstat_failed", fmt.Sprintf("candidate is not an inspectable directory: %v", err))
	}
	leftover, err := vcs.UnregisteredLeftoverContext(ctx, path)
	if err != nil {
		return unsafeApply("worktree_registry_indeterminate", fmt.Sprintf("leftover registry probe failed: %v", err))
	}
	if !leftover {
		return unsafeApply("worktree_not_leftover", "candidate is not an unregistered linked-worktree leftover")
	}
	if verdict := a.probeOpenHandlesContext(ctx, path, true); !verdict.Safe {
		return verdict
	}
	return model.ApplySafety{Safe: true, Code: "leftover_worktree_apply_safety_complete", Detail: "unregistered gitdir leftover with no open handles"}
}

// ProbeWorktreeApplySafety runs the destroy-scope conjunction that differs
// fundamentally from cache safety: tracked content is expected, but the
// linked-worktree registry, private operation state, live remote containment,
// both open-handle scopes, and ignored credential content must all pass.
func (a *Adapter) ProbeWorktreeApplySafety(path, remote string) model.ApplySafety {
	return a.ProbeWorktreeApplySafetyContext(context.Background(), path, remote)
}

// ProbeJudgedWorktreeApplySafety retains all local safety checks. The caller
// must separately re-read and verify admission under the storage lock.
func (a *Adapter) ProbeJudgedWorktreeApplySafety(path string) model.ApplySafety {
	return a.probeWorktreeSafety(context.Background(), path, "", true)
}
func (a *Adapter) ProbeWorktreeApplySafetyContext(parent context.Context, path, remote string) model.ApplySafety {
	return a.probeWorktreeSafety(parent, path, remote, false)
}
func (a *Adapter) probeWorktreeSafety(parent context.Context, path, remote string, judged bool) model.ApplySafety {
	return a.probeWorktreeSafetyWith(parent, path, remote, judged, false)
}

func (a *Adapter) probeWorktreeSafetyWith(parent context.Context, path, remote string, judged, ignoredCopies bool) model.ApplySafety {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return unsafeApply("worktree_probe_timeout", "worktree safety evaluation did not start before its deadline")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return unsafeApply("worktree_probe_lstat_failed", fmt.Sprintf("candidate is not an inspectable directory: %v", err))
	}
	registered, err := vcs.IsRegisteredLinkedContext(ctx, path)
	if err != nil {
		return unsafeApply("worktree_registration_indeterminate", err.Error())
	}
	if !registered {
		return unsafeApply("worktree_not_registered", "the repository registry does not name the exact candidate")
	}
	registration, registrationAnswer := vcsgit.RegisteredContext(ctx, path)
	if registrationAnswer.Verdict != vcsgit.Yes {
		return unsafeApply("worktree_registration_indeterminate", registrationAnswer.Reason)
	}
	if err := vcs.CheckPatchPreservabilityContext(ctx, path); err != nil {
		return unsafeApply("worktree_patch_not_preservable", err.Error())
	}
	if judged {
		private := vcsgit.JudgedPrivateStateContext(ctx, registration)
		if private.Verdict != vcsgit.Yes {
			return unsafeApply("worktree_not_clean", private.Reason)
		}
	} else {
		clean := vcsgit.CleanContext(ctx, path, registration, true)
		if clean.Verdict != vcsgit.Yes {
			return unsafeApply("worktree_not_clean", clean.Reason)
		}
		synced := vcs.SyncedContext(ctx, path, remote)
		if synced.Status != vcs.SyncPassed {
			return unsafeApply("worktree_not_synced", synced.Reason)
		}
	}
	if verdict := a.probeOpenHandlesContext(ctx, path, true); !verdict.Safe {
		return verdict
	}
	adminInfo, err := os.Lstat(registration.AdminDir)
	if err != nil || !adminInfo.IsDir() {
		return unsafeApply("worktree_admin_probe_failed", fmt.Sprintf("administrative directory is not inspectable: %v", err))
	}
	if verdict := a.probeOpenHandlesContext(ctx, registration.AdminDir, true); !verdict.Safe {
		return unsafeApply("worktree_admin_"+verdict.Code, verdict.Detail)
	}
	if verdict := a.probeWorktreeIgnoredContent(ctx, path, registration, ignoredCopies); !verdict.Safe {
		return verdict
	}
	return model.ApplySafety{Safe: true, Code: "worktree_apply_safety_complete", Detail: "registration, private state, live remote containment, tree and admin handles, and ignored credential probes passed", AdministrativeRoot: registration.AdminDir}
}

// ProbeWorktreeContentActivity runs only the final local gates. The remover
// already owns HEAD.lock; repeating private-state checks would reject that lock.
// Handles/cwd are checked first; the ignored-content/credential probe is last,
// so recursive handle scanning does not widen the ignored-file check window.
func (a *Adapter) ProbeWorktreeContentActivity(parent context.Context, path string, options model.WorktreeSafetyOptions) model.ApplySafety {
	policy := model.IgnoredSalvage(parent)
	policy.Enabled, policy.MaxBytes = options.SalvageIgnored, options.SalvageIgnoredMaxBytes
	policy.DiscardDisposable = options.DiscardIgnored
	parent = model.WithIgnoredSalvage(parent, policy)
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	registration, answer := vcsgit.RegisteredContext(ctx, path)
	if answer.Verdict != vcsgit.Yes {
		return unsafeApply("worktree_registration_indeterminate", answer.Reason)
	}
	if verdict := a.probeOpenHandlesContext(ctx, path, true); !verdict.Safe {
		return verdict
	}
	if verdict := a.probeOpenHandlesContext(ctx, registration.AdminDir, true); !verdict.Safe {
		return verdict
	}
	if verdict := a.probeWorktreeIgnoredContent(ctx, path, registration, options.IgnoredCopiesOfPrimary); !verdict.Safe {
		return verdict
	}
	if err := ctx.Err(); err != nil {
		return unsafeApply("worktree_probe_timeout", "final local probe exceeded its deadline")
	}
	return model.ApplySafety{Safe: true, AdministrativeRoot: registration.AdminDir, Detail: "final ignored-content, credential, open-handle and cwd probes passed after archival"}
}

// ProbeWorktreeIgnoredContent is a read-only admission probe, independent of
// final removal safety. Re-read both candidate and prescribed primary copies
// every invocation: the judgment snapshot does not bind ignored file bytes.
func (a *Adapter) ProbeWorktreeIgnoredContent(parent context.Context, path string, ignoredCopiesOfPrimary bool) model.ApplySafety {
	return a.probeWorktreeIgnoredAdmission(parent, path, ignoredCopiesOfPrimary)
}

// ProbeNativeWorktreeIgnoredContent shares the native Git/filesystem reader
// across platforms. Its policy helpers historically live in this package, but
// this path initializes only the Git runner and deadline, without the platform
// constructor, Darwin tools, or mutation. Admission is not full removal safety.
func ProbeNativeWorktreeIgnoredContent(parent context.Context, path string, ignoredCopiesOfPrimary bool) model.ApplySafety {
	reader := &Adapter{ApplyRunner: ExecApplyProbeRunner{}, Timeout: 30 * time.Second}
	return reader.probeWorktreeIgnoredAdmission(parent, path, ignoredCopiesOfPrimary)
}

func (a *Adapter) probeWorktreeIgnoredAdmission(parent context.Context, path string, ignoredCopiesOfPrimary bool) model.ApplySafety {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	if ctx.Err() != nil {
		return unsafeApply("worktree_probe_timeout", "ignored-content admission did not start before its deadline")
	}
	registration, answer := vcsgit.RegisteredContext(ctx, path)
	if answer.Verdict != vcsgit.Yes {
		return unsafeApply("worktree_registration_indeterminate", answer.Reason)
	}
	return a.probeWorktreeIgnoredContent(ctx, path, registration, ignoredCopiesOfPrimary)
}

func (a *Adapter) probeWorktreeIgnoredContent(ctx context.Context, path string, registration vcsgit.Registration, ignoredCopies bool) model.ApplySafety {
	return a.probeWorktreeIgnoredContentCollect(ctx, path, registration, ignoredCopies, nil)
}
func (a *Adapter) probeWorktreeIgnoredContentCollect(ctx context.Context, path string, registration vcsgit.Registration, ignoredCopies bool, files map[string][]byte) model.ApplySafety {
	return a.probeWorktreeIgnoredContentDisposable(ctx, path, registration, ignoredCopies, files, nil)
}

// probeWorktreeIgnoredContentDisposable also lists, when disposable is non-nil,
// every leaf the disposal policy admitted, in admission order.
func (a *Adapter) probeWorktreeIgnoredContentDisposable(ctx context.Context, path string, registration vcsgit.Registration, ignoredCopies bool, files map[string][]byte, disposable *[]string) model.ApplySafety {
	var allow ignoredCopyAllowance
	if ignoredCopies {
		allow = primaryCopyAllowance(ctx, path, registration)
	}
	salvageFailure := safeApply()
	allow = salvageAllowance(ctx, path, allow, files, &salvageFailure)
	var discarded model.IgnoredDiscardCounts
	allow = disposalAllowance(ctx, path, allow, &salvageFailure, &discarded, disposable)
	ignored, verdict := a.gitPathsContext(ctx, path, ".", "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory", "--", ".")
	if !verdict.Safe {
		return verdict
	}
	for _, ignoredRel := range ignored {
		cleaned := filepath.ToSlash(filepath.Clean(ignoredRel))
		if filepath.IsAbs(ignoredRel) || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
			return unsafeApply("git_ignored_scope_ambiguous", "git returned an ignored path outside the worktree")
		}
		if verdict := probeIgnoredEntryAllowing(ctx, path, cleaned, allow); !verdict.Safe {
			if !salvageFailure.Safe {
				return salvageFailure
			}
			// Remote containment alone never waives unique ignored drafts.
			return verdict
		}
	}
	if model.IgnoredSalvage(ctx).DiscardDisposable && !salvageFailure.Safe {
		return salvageFailure
	}
	if sink := model.IgnoredSalvage(ctx).Discarded; sink != nil {
		*sink = discarded
	}
	return model.ApplySafety{Safe: true, Detail: "ignored-content admission completed", AdministrativeRoot: registration.AdminDir}
}

func (a *Adapter) probeOpenHandles(path string, directory bool) model.ApplySafety {
	ctx, cancel := a.openHandleContext(directory)
	defer cancel()
	return a.probeOpenHandlesWithContext(ctx, path, directory)
}

func (a *Adapter) probeOpenHandlesContext(parent context.Context, path string, directory bool) model.ApplySafety {
	if parent == nil {
		parent = context.Background()
	}
	timeout := a.Timeout
	if directory {
		timeout = a.DirectoryProbeTimeout
	}
	if timeout <= 0 {
		if directory {
			timeout = 60 * time.Second
		} else {
			timeout = 5 * time.Second
		}
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	return a.probeOpenHandlesWithContext(ctx, path, directory)
}

func (a *Adapter) probeOpenHandlesWithContext(ctx context.Context, path string, directory bool) model.ApplySafety {
	if a.OpenHandleProbe != nil {
		if ctx.Err() != nil {
			return unsafeApply("open_handle_probe_timeout", "open-handle probe did not start before its deadline")
		}
		verdict := a.OpenHandleProbe(ctx, path, directory)
		if verdict.Safe && ctx.Err() != nil {
			return unsafeApply("open_handle_probe_timeout", "open-handle probe did not complete before its deadline")
		}
		return verdict
	}
	if a.ApplyRunner == nil {
		return unsafeApply("open_handle_tool_missing", "the apply probe runner is unavailable")
	}
	args := []string{"-nP", "-F0"}
	if directory {
		empty, emptyErr := boundedfs.ImmediateEmpty(path)
		if emptyErr == nil && empty {
			args = append(args, "--", path)
		} else {
			args = append(args, "+D", path)
		}
	} else {
		args = append(args, "--", path)
	}
	out, err := a.ApplyRunner.Run(ctx, lsofPath, args...)
	ctxErr := ctx.Err()
	if ctxErr != nil {
		return unsafeApply("open_handle_probe_timeout", "lsof did not complete before its deadline")
	}
	if err != nil && out.ExitCode != 1 {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return unsafeApply("open_handle_tool_missing", "lsof could not be executed")
		}
		if permissionDiagnostic(out.Stderr, err) {
			return unsafeApply("open_handle_probe_permission_denied", "lsof was denied permission")
		}
		return unsafeApply("open_handle_probe_failed", fmt.Sprintf("lsof failed with exit %d", out.ExitCode))
	}
	if len(out.Stderr) != 0 {
		if permissionDiagnostic(out.Stderr, err) {
			return unsafeApply("open_handle_probe_permission_denied", "lsof reported a permission denial")
		}
		return unsafeApply("open_handle_probe_ambiguous", "lsof emitted diagnostics; absence of handles was not proven")
	}
	switch {
	case len(out.Stdout) > 0:
		if out.Stdout[0] != 'p' || !bytes.Contains(out.Stdout, []byte{0}) {
			return unsafeApply("open_handle_probe_ambiguous", "lsof emitted an unrecognised field result")
		}
		return unsafeApply("open_handle_present", "lsof reported an open handle at or below the exact target")
	case out.ExitCode == 1 && len(out.Stdout) == 0:
		if a.processClaims != nil {
			claimed, err := a.processClaims(ctx, path)
			if err != nil {
				if ctx.Err() != nil {
					return unsafeApply("open_handle_probe_timeout", "process metadata inspection exceeded the open-handle deadline")
				}
				return unsafeApply("open_handle_probe_failed", err.Error())
			}
			if claimed {
				return unsafeApply("open_handle_present", "a process working directory or explicit build target is at or below the exact target")
			}
		}
		return model.ApplySafety{Safe: true, Code: "open_handle_probe_clear", Detail: "lsof completed with no open handle"}
	default:
		return unsafeApply("open_handle_probe_ambiguous", fmt.Sprintf("lsof returned exit %d with an unexpected output shape", out.ExitCode))
	}
}

func gitExit128Failure(verdict model.ApplySafety) bool {
	return verdict.Code == "git_probe_failed" && strings.Contains(verdict.Detail, "exit 128")
}

// swiftBuildCache is true only for the parent/child pair that is a regenerable
// Swift cache. The same child name elsewhere is ordinary source and stays retained.
func swiftBuildCache(path string) bool {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(path)), "/")
	if len(parts) < 2 || parts[len(parts)-2] != "swift-build" {
		return false
	}
	parents, ok := generatedArtifactChildren[parts[len(parts)-1]]
	if !ok {
		return false
	}
	_, ok = parents["swift-build"]
	return ok
}

func (a *Adapter) gitRepository(path string, directory bool) (string, model.ApplySafety) {
	return a.gitRepositoryContext(context.Background(), path, directory)
}

func (a *Adapter) gitRepositoryContext(ctx context.Context, path string, directory bool) (string, model.ApplySafety) {
	if a.ApplyRunner == nil {
		return "", unsafeApply("git_tool_missing", "the apply probe runner is unavailable")
	}
	start := path
	if !directory {
		start = filepath.Dir(path)
	}
	out, verdict := a.runGitContext(ctx, start, "rev-parse", "--show-toplevel")
	if !verdict.Safe {
		if verdict.Code == "git_probe_not_repository" {
			if absent := confirmNoGitAuthorityContext(ctx, start); !absent.Safe {
				return "", absent
			}
			return "", model.ApplySafety{Safe: true, Code: "git_not_repository", Detail: "git proved the exact target is outside a repository"}
		}
		return "", verdict
	}
	if len(out.Stderr) != 0 || out.ExitCode != 0 {
		return "", unsafeApply("git_probe_ambiguous", "git repository discovery returned unexpected diagnostics")
	}
	repo := strings.TrimSuffix(string(out.Stdout), "\n")
	if repo == "" || strings.Contains(repo, "\n") || !filepath.IsAbs(repo) {
		return "", unsafeApply("git_probe_ambiguous", "git repository discovery returned an invalid root")
	}
	return filepath.Clean(repo), model.ApplySafety{Safe: true}
}

func confirmNoGitAuthority(start string) model.ApplySafety {
	return confirmNoGitAuthorityContext(context.Background(), start)
}

func confirmNoGitAuthorityContext(ctx context.Context, start string) model.ApplySafety {
	current := filepath.Clean(start)
	for {
		if err := ctx.Err(); err != nil {
			return unsafeApply("git_probe_timeout", "git ancestry probe did not complete before its deadline")
		}
		if _, err := os.Lstat(current); err != nil {
			return unsafeApply("git_probe_permission_denied", fmt.Sprintf("git ancestry %q could not be examined: %v", current, err))
		}
		marker := filepath.Join(current, ".git")
		if _, err := os.Lstat(marker); err == nil {
			return unsafeApply("git_probe_ambiguous", fmt.Sprintf("git reported no repository despite authority marker %q", marker))
		} else if !errors.Is(err, fs.ErrNotExist) {
			if errors.Is(err, fs.ErrPermission) {
				return unsafeApply("git_probe_permission_denied", fmt.Sprintf("git authority marker %q could not be examined: %v", marker, err))
			}
			return unsafeApply("git_probe_failed", fmt.Sprintf("git authority marker %q could not be examined: %v", marker, err))
		}
		parent := filepath.Dir(current)
		if parent == current {
			return model.ApplySafety{Safe: true}
		}
		current = parent
	}
}

func (a *Adapter) gitPaths(repo, rel string, args ...string) ([]string, model.ApplySafety) {
	return a.gitPathsContext(context.Background(), repo, rel, args...)
}

func (a *Adapter) gitPathsContext(ctx context.Context, repo, rel string, args ...string) ([]string, model.ApplySafety) {
	out, verdict := a.runGitContext(ctx, repo, append([]string{"--literal-pathspecs"}, args...)...)
	if !verdict.Safe {
		return nil, verdict
	}
	if out.ExitCode != 0 || len(out.Stderr) != 0 {
		return nil, unsafeApply("git_probe_ambiguous", "git path inspection returned unexpected diagnostics")
	}
	paths, ok := nulPaths(out.Stdout)
	if !ok {
		return nil, unsafeApply("git_probe_ambiguous", "git path inspection did not return a complete NUL-delimited result")
	}
	sort.Strings(paths)
	return paths, model.ApplySafety{Safe: true, Detail: rel}
}

func (a *Adapter) runGit(directory string, args ...string) (ApplyProbeOutput, model.ApplySafety) {
	ctx, cancel := a.probeContext()
	defer cancel()
	return a.runGitWithContext(ctx, directory, args...)
}

func (a *Adapter) runGitContext(parent context.Context, directory string, args ...string) (ApplyProbeOutput, model.ApplySafety) {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, a.timeout())
	defer cancel()
	return a.runGitWithContext(ctx, directory, args...)
}

func (a *Adapter) runGitWithContext(ctx context.Context, directory string, args ...string) (ApplyProbeOutput, model.ApplySafety) {
	base := []string{"--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-C", directory}
	out, err := a.ApplyRunner.Run(ctx, gitPath, append(base, args...)...)
	ctxErr := ctx.Err()
	if ctxErr != nil {
		return out, unsafeApply("git_probe_timeout", "git did not complete before its deadline")
	}
	if err == nil {
		return out, model.ApplySafety{Safe: true}
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return out, unsafeApply("git_tool_missing", "git could not be executed")
	}
	if permissionDiagnostic(out.Stderr, err) {
		return out, unsafeApply("git_probe_permission_denied", "git was denied permission")
	}
	if out.ExitCode == 128 && strings.Contains(string(out.Stderr), "not a git repository") {
		return out, unsafeApply("git_probe_not_repository", "git reported that the target is outside a repository")
	}
	if errors.Is(err, boundedexec.ErrOutputLimit) {
		return out, unsafeApply("git_probe_failed", "git output exceeded the bounded authority output limit; inspection is incomplete")
	}
	return out, unsafeApply("git_probe_failed", fmt.Sprintf("git failed with exit %d", out.ExitCode))
}

func nulPaths(data []byte) ([]string, bool) {
	if len(data) == 0 {
		return []string{}, true
	}
	if data[len(data)-1] != 0 {
		return nil, false
	}
	parts := bytes.Split(data[:len(data)-1], []byte{0})
	paths := make([]string, 0, len(parts))
	for _, part := range parts {
		if len(part) == 0 || bytes.Contains(part, []byte{'\n'}) {
			return nil, false
		}
		paths = append(paths, filepath.ToSlash(string(part)))
	}
	return paths, true
}

// probeIgnoredEntry checks one compact ignored entry from Git. Generated
// directories receive a bounded shallow name probe, never a dependency walk.
func probeIgnoredEntry(repo, ignoredRel string) model.ApplySafety {
	return probeIgnoredEntryContext(context.Background(), repo, ignoredRel)
}

func probeIgnoredEntryContext(ctx context.Context, repo, ignoredRel string) model.ApplySafety {
	return probeIgnoredEntryAllowing(ctx, repo, ignoredRel, nil)
}

// probeIgnoredEntryAllowing is probeIgnoredEntryContext with an allowance for
// individual files that hold nothing unique. Directories are never waived.
func probeIgnoredEntryAllowing(ctx context.Context, repo, ignoredRel string, allow ignoredCopyAllowance) model.ApplySafety {
	if !generatedArtifactPath(ignoredRel) {
		// Git's compact listing can collapse a source parent containing only
		// ignored generated children. Establish the allowlist down to each
		// generated boundary, then prune before entering its dependency store.
		return probeIgnoredParentContext(ctx, repo, ignoredRel, allow)
	}
	// Even generated artifacts retain high-confidence marker checks at their
	// root. Packaged application contents are exempt only under build roots.
	if marker := ignoredCredentialMarker(ignoredRel); marker != "" && !model.IgnoredSalvage(ctx).DiscardDisposable && !allow.covers(ignoredRel) {
		return unsafeApply("ignored_credential_marker", fmt.Sprintf("ignored path %q matches credential marker %q", ignoredRel, marker))
	}
	full := filepath.Join(repo, filepath.FromSlash(ignoredRel))
	entry, err := os.Lstat(full)
	if err != nil {
		return unsafeApply("credential_probe_lstat_failed", fmt.Sprintf("ignored path %q could not be examined: %v", ignoredRel, err))
	}
	if model.IgnoredSalvage(ctx).DiscardDisposable && !entry.IsDir() && (ignoredCredentialMarker(ignoredRel) != "" || entry.Mode()&fs.ModeSymlink != 0) {
		if allow.covers(ignoredRel) {
			return safeApply()
		}
		return unsafeApply("credential_probe_partial", "ignored disposal entry could not be inspected safely")
	}
	switch {
	case entry.Mode()&fs.ModeSymlink != 0:
		return safeApply()
	case entry.IsDir():
		return probeIgnoredDirectoryAllowing(ctx, repo, full, allow)
	case !entry.Mode().IsRegular():
		return unsafeApply("credential_probe_partial", fmt.Sprintf("ignored path %q is not a regular file, directory, or symlink", ignoredRel))
	}
	return safeApply()
}

// Tests lower this to prove that incomplete required scopes fail closed.
var worktreeSafetyEntryLimit = boundedfs.MaxWorktreeEntries

// probeIgnoredParentContext resolves compact non-generated parents without
// asking Git for a transcript of every dependency leaf.
func probeIgnoredParentContext(ctx context.Context, repo, rel string, allow ignoredCopyAllowance) model.ApplySafety {
	verdict := safeApply()
	err := boundedfs.Walk(ctx, filepath.Join(repo, filepath.FromSlash(rel)), worktreeSafetyEntryLimit, boundedfs.MaxDepth, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		child, err := filepath.Rel(repo, path)
		if err != nil {
			return err
		}
		child = filepath.ToSlash(child)
		if generatedArtifactPath(child) {
			verdict = probeIgnoredEntryAllowing(ctx, repo, child, allow)
			if !verdict.Safe {
				return fs.SkipAll
			}
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.IsDir() {
			if model.IgnoredSalvage(ctx).DiscardDisposable && entry.Type()&fs.ModeSymlink != 0 && allow.covers(child) {
				return nil
			}
			if (model.IgnoredSalvage(ctx).Enabled || model.IgnoredSalvage(ctx).DiscardDisposable) && !entry.Type().IsRegular() {
				verdict = unsafeApply("ignored_content_not_allowlisted", "ignored salvage refuses symlinks and special files")
				return fs.SkipAll
			}
			// Keep content-qualified generated files outside the salvage budget,
			// just like generated directory boundaries above. Credential markers
			// are never eligible for this generated-file shortcut.
			if model.IgnoredSalvage(ctx).Enabled && ignoredCredentialMarker(child) == "" && (generatedLocalProperties(path) || generatedToolArtifact(path)) {
				return nil
			}
			if allow.covers(child) || ((!model.IgnoredSalvage(ctx).DiscardDisposable || ignoredCredentialMarker(child) == "") && generatedLocalProperties(path)) {
				return nil
			}
			if marker := ignoredCredentialMarker(child); marker != "" {
				verdict = unsafeApply("ignored_credential_marker", fmt.Sprintf("ignored path %q matches credential marker %q", child, marker))
				return fs.SkipAll
			}
			// A link has no content of its own. Credential names are refused above.
			// Scratch under .tmp admits regular files only, so a symlink there
			// stays refused: its target may sit outside the tree.
			if entry.Type()&fs.ModeSymlink != 0 && !underDotTmp(child) && !model.IgnoredSalvage(ctx).Enabled {
				return nil
			}
			if generatedToolArtifact(path) {
				return nil
			}
			verdict = unsafeApply("ignored_content_not_allowlisted", fmt.Sprintf("ignored path %q is not a known generated artifact", child))
			return fs.SkipAll
		}
		if marker := ignoredCredentialMarker(child); marker != "" && !model.IgnoredSalvage(ctx).DiscardDisposable {
			verdict = unsafeApply("ignored_credential_marker", fmt.Sprintf("ignored path %q matches credential marker %q", child, marker))
			return fs.SkipAll
		}
		// uv and python -m venv name the directory venv-<version>. Exact
		// "venv" is already a generated component; the suffixed name is not,
		// so the walk reaches .lock before any generated match.
		if versionedVirtualenvComponent(filepath.Base(path)) {
			verdict = admitVersionedVirtualenv(ctx, repo, path, allow)
			if !verdict.Safe {
				return fs.SkipAll
			}
			return fs.SkipDir
		}
		if versionedVirtualenvBin(child) {
			verdict = admitVersionedVirtualenvBin(ctx, repo, path, allow)
			if !verdict.Safe {
				return fs.SkipAll
			}
			return fs.SkipDir
		}
		if versionedVirtualenvLib(child) {
			// lib/ is the installed dependency store. A valid pyvenv.cfg is
			// what proves the parent is a virtualenv; the store then gets the
			// same shallow credential probe as an exact "venv" component.
			// Files that merely sit beside that store stay refused.
			if !versionedVirtualenvProven(filepath.Dir(path)) {
				verdict = unsafeApply("ignored_content_not_allowlisted", fmt.Sprintf("ignored path %q is not a known generated artifact", child))
				return fs.SkipAll
			}
			verdict = probeIgnoredDirectoryAllowing(ctx, repo, path, allow)
			if !verdict.Safe {
				return fs.SkipAll
			}
			return fs.SkipDir
		}
		return nil
	})
	if err != nil {
		return unsafeApply("credential_probe_partial", fmt.Sprintf("ignored parent %q could not be examined: %v", rel, err))
	}
	return verdict
}

// probeIgnoredDirectory inspects a generated root's entries and the entries of
// its direct child directories (depth two). Deeper generated stores are outside
// this probe's assurance, not an incomplete traversal. Required reads and entry
// budgets still fail closed. Non-generated directories retain the full probe.
func probeIgnoredDirectory(repo, root string) model.ApplySafety {
	return probeIgnoredDirectoryContext(context.Background(), repo, root)
}

func probeIgnoredDirectoryContext(ctx context.Context, repo, root string) model.ApplySafety {
	return probeIgnoredDirectoryAllowing(ctx, repo, root, nil)
}

func probeIgnoredDirectoryAllowing(ctx context.Context, repo, root string, allow ignoredCopyAllowance) model.ApplySafety {
	verdict := safeApply()
	maxDepth := boundedfs.MaxDepth
	rel, err := filepath.Rel(repo, root)
	if err != nil {
		return unsafeApply("credential_probe_partial", err.Error())
	}
	if (generatedArtifactPath(rel) || versionedVirtualenvLib(rel)) && !(model.IgnoredSalvage(ctx).DiscardDisposable && ignoredCredentialMarker(rel) != "") {
		maxDepth = 2
	}
	err = boundedfs.Walk(ctx, root, worktreeSafetyEntryLimit, maxDepth, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relToRepo, err := filepath.Rel(repo, current)
		if err != nil {
			return err
		}
		relToRepo = filepath.ToSlash(relToRepo)
		if model.IgnoredSalvage(ctx).DiscardDisposable && entry.IsDir() && current != root && ignoredCredentialMarker(rel) == "" && ignoredCredentialMarker(relToRepo) != "" {
			verdict = probeIgnoredParentContext(ctx, repo, relToRepo, allow)
			if !verdict.Safe {
				return fs.SkipAll
			}
			return fs.SkipDir
		}
		if marker := ignoredCredentialMarker(relToRepo); marker != "" && ((entry.IsDir() && !model.IgnoredSalvage(ctx).DiscardDisposable) || (!entry.IsDir() && !allow.covers(relToRepo))) {
			verdict = unsafeApply("ignored_credential_marker", fmt.Sprintf("ignored path %q matches credential marker %q", relToRepo, marker))
			return fs.SkipAll
		}
		if model.IgnoredSalvage(ctx).DiscardDisposable && !entry.IsDir() {
			if !entry.Type().IsRegular() && entry.Type()&fs.ModeSymlink == 0 {
				return fs.ErrInvalid
			}
			if entry.Type()&fs.ModeSymlink != 0 && !allow.covers(relToRepo) {
				return fs.ErrInvalid
			}
		}
		if entry.IsDir() && compiledApplicationBundlePath(relToRepo) {
			return fs.SkipDir
		}
		// An entry whose metadata cannot be read is an entry this probe cannot
		// account for, which is a walk that did not finish.
		if _, err := entry.Info(); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return unsafeApply("credential_probe_partial", fmt.Sprintf("ignored directory %q could not complete its required credential scope: %v", root, err))
	}
	return verdict
}

func safeApply() model.ApplySafety {
	return model.ApplySafety{Safe: true}
}

func withinLiteralPath(candidate, path string) bool {
	candidate, path = filepath.ToSlash(filepath.Clean(candidate)), filepath.ToSlash(filepath.Clean(path))
	return path == candidate || strings.HasPrefix(path, candidate+"/")
}

func generatedArtifactPath(path string) bool {
	components := strings.Split(filepath.ToSlash(filepath.Clean(path)), "/")
	for index, component := range components {
		if _, ok := generatedArtifactComponents[component]; ok {
			return true
		}
		for suffix := range generatedArtifactSuffixes {
			if len(component) > len(suffix) && strings.HasSuffix(component, suffix) {
				return true
			}
		}
		if parents, ok := generatedArtifactChildren[component]; ok && index > 0 {
			if _, ok := parents[components[index-1]]; ok {
				return true
			}
		}
	}
	return false
}

// generatedLocalProperties proves an ignored Android local.properties holds
// only tool-written SDK locations. Any other key, an unreadable file, or one
// larger than a local.properties can plausibly be refuses.
func generatedLocalProperties(full string) bool {
	if filepath.Base(full) != "local.properties" {
		return false
	}
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return false
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") {
			continue
		}
		key, _, found := strings.Cut(line, "=")
		if !found {
			return false
		}
		if _, ok := androidLocalPropertyKeys[strings.TrimSpace(key)]; !ok {
			return false
		}
	}
	return true
}

// generatedToolArtifact is a content- or name-bounded waiver for one ignored
// file a tool wrote. It does not admit the directory around that file.
func generatedToolArtifact(full string) bool {
	// Name and Mach-O magic identify a built hostctl, including one that
	// happens to sit under .tmp. The scratch rule below would otherwise
	// secret-scan it and apply the smaller text cap.
	if builtHostctlBinary(full) {
		return true
	}
	if underDotTmp(full) {
		return dotTmpScratch(full)
	}
	base := filepath.Base(full)
	switch {
	case strings.HasSuffix(base, ".g.dart"):
		return generatedDartFile(full)
	case base == "uv.lock":
		return uvLockArtifact(full)
	case base == "PKG-INFO":
		return eggInfoPkgInfo(full)
	}
	switch base {
	case "actionlint":
		return vendoredActionlint(full)
	case "node":
		return stagedResourceNode(full)
	case ".lock", "pyvenv.cfg", ".gitignore", "CACHEDIR.TAG":
		return versionedVirtualenvRootFile(full)
	default:
		return versionedVirtualenvBinFile(full)
	}
}

// generatedDartFile admits build_runner output: a regular file of at most
// 4 MiB whose first 2 KiB contains the generator banner. A hand-written
// .g.dart without that banner refuses. Secret-shaped text refuses, including
// an Envied field assigned a string (`apiKey = "..."`). `= null` is the
// generator's empty template and stays.
func generatedDartFile(full string) bool {
	if !strings.HasSuffix(filepath.Base(full), ".g.dart") {
		return false
	}
	data, ok := boundedRegular(full, 4<<20)
	if !ok {
		return false
	}
	head := data
	if len(head) > 2<<10 {
		head = head[:2<<10]
	}
	if !bytes.Contains(head, []byte("GENERATED CODE - DO NOT MODIFY")) {
		return false
	}
	return !toolTextLooksSecret(data)
}

// uvLockArtifact admits a uv lockfile: a regular file of at most 16 MiB whose
// first 64 KiB is a TOML header containing `version = ` and
// `requires-python = `. A file that does not parse as that header, or whose
// text looks secret, refuses.
func uvLockArtifact(full string) bool {
	if filepath.Base(full) != "uv.lock" {
		return false
	}
	data, ok := boundedRegular(full, 16<<20)
	if !ok {
		return false
	}
	prefix := data
	if len(prefix) > 64<<10 {
		prefix = prefix[:64<<10]
	}
	return uvLockHeader(prefix) && !toolTextLooksSecret(data)
}

// uvLockHeader reports whether prefix's leading key lines are a uv header.
// The scan stops at the first table. A non-empty line that is not a comment,
// a `key = value` assignment, or a line inside a multiline array refuses.
// uv writes resolution-markers, supported-markers, and required-markers as
// arrays in that preamble, including nested conflicts lists.
func uvLockHeader(prefix []byte) bool {
	sawVersion, sawPython := false, false
	depth := 0
	for _, line := range bytes.Split(prefix, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		if depth == 0 && line[0] == '[' {
			break
		}
		if depth == 0 {
			if !bytes.Contains(line, []byte(" = ")) {
				return false
			}
			if bytes.HasPrefix(line, []byte("version = ")) {
				sawVersion = true
			}
			if bytes.HasPrefix(line, []byte("requires-python = ")) {
				sawPython = true
			}
		}
		depth += bytes.Count(line, []byte("[")) - bytes.Count(line, []byte("]"))
		if depth < 0 {
			return false
		}
	}
	return sawVersion && sawPython
}

// eggInfoPkgInfo admits setuptools PKG-INFO inside a *.egg-info directory.
// The file must be regular, at most 4 MiB, and start with `Metadata-Version:`.
// The same bytes outside that directory refuse, as does secret-shaped text.
func eggInfoPkgInfo(full string) bool {
	if filepath.Base(full) != "PKG-INFO" || !hasEggInfoComponent(full) {
		return false
	}
	data, ok := boundedRegular(full, 4<<20)
	if !ok {
		return false
	}
	// Metadata-Version is line 1, so the marker is inside a 4 KiB prefix.
	// The rest of the file, up to the size cap, still has to pass the secret check.
	if !bytes.HasPrefix(data, []byte("Metadata-Version:")) {
		return false
	}
	return !toolTextLooksSecret(data)
}

// hasEggInfoComponent reports a path component matching *.egg-info. The
// component must have a name before the suffix, so a directory named
// exactly egg-info does not qualify.
func hasEggInfoComponent(full string) bool {
	for _, part := range strings.Split(filepath.ToSlash(filepath.Clean(full)), "/") {
		name, ok := strings.CutSuffix(part, ".egg-info")
		if ok && name != "" {
			return true
		}
	}
	return false
}

// toolTextLooksSecret is ignoredTextLooksSecret plus the shapes tool files
// actually write. Needles there are `api_key=` with no space; TOML and Dart
// write `key = "value"`. CamelCase `apiKey`, `apiSecret`, and `secretKey`
// assigned a quoted string fold onto the snake_case needles; `= null` is
// the Envied empty template and stays.
func toolTextLooksSecret(data []byte) bool {
	if ignoredTextLooksSecret(data) {
		return true
	}
	compact := bytes.ReplaceAll(bytes.ToLower(data), []byte(" "), nil)
	compact = bytes.ReplaceAll(compact, []byte("\t"), nil)
	compact = bytes.ReplaceAll(compact, []byte("apikey=\""), []byte("api_key=\""))
	compact = bytes.ReplaceAll(compact, []byte("apikey='"), []byte("api_key='"))
	compact = bytes.ReplaceAll(compact, []byte("apisecret=\""), []byte("api_secret=\""))
	compact = bytes.ReplaceAll(compact, []byte("apisecret='"), []byte("api_secret='"))
	compact = bytes.ReplaceAll(compact, []byte("secretkey=\""), []byte("secret_key=\""))
	compact = bytes.ReplaceAll(compact, []byte("secretkey='"), []byte("secret_key='"))
	return ignoredTextLooksSecret(compact)
}

// underDotTmp reports a .tmp directory component above the leaf. A file whose
// own name is .tmp is not session scratch.
func underDotTmp(path string) bool {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(path)), "/")
	for i, part := range parts {
		if part == ".tmp" && i+1 < len(parts) {
			return true
		}
	}
	return false
}

// dotTmpScratch admits one regular file under .tmp of at most 8 MiB whose
// bytes are not secret-shaped. Agent runners write session scratch there and
// gitignore it. A symlink, fifo, unreadable file, or anything larger refuses.
// The directory is not waived; the parent walk still visits each leaf.
func dotTmpScratch(full string) bool {
	if !underDotTmp(full) {
		return false
	}
	// A Mach-O under .tmp is a built test/smoke binary (anx, anx-core): go
	// test output, regenerable from the source beside it. Magic and the
	// global size cap are the proof; secret text never carries Mach-O magic.
	// An ar archive opening on __.PKGDEF is go build's package archive
	// output (compiled objects), same regenerable class.
	info, err := os.Lstat(full)
	if err == nil && info.Mode().IsRegular() && info.Size() >= 4 && info.Size() <= 128<<20 {
		if f, err := os.Open(full); err == nil {
			var magic [17]byte
			n, readErr := f.Read(magic[:])
			closer := func() { f.Close() }
			isMacho := n >= 4 && (readErr == nil || readErr == io.EOF) && machoOrFatMagic(magic[:n])
			isPkgArchive := n >= 17 && (readErr == nil || readErr == io.EOF) &&
				bytes.HasPrefix(magic[:], []byte("!<arch>\n")) && bytes.HasPrefix(magic[8:], []byte("__.PKGDEF"))
			if isMacho || isPkgArchive {
				closer()
				return true
			}
			closer()
		}
	}
	// Go's module cache and test fixtures embed the standard testcert PEM
	// literal ("PRIVATE KEY"), so the text-shape check alone would veto
	// regenerable build-cache objects. Everything else stays bounded text.
	data, ok := boundedRegular(full, 8<<20)
	if !ok {
		return false
	}
	return !ignoredTextLooksSecret(data) || goBuildCacheObject(data)
}

// goBuildCacheObject recognizes the Go build cache's portable file format:
// version/action/size lines followed by a blank line. Only files that also
// passed the secret-shape refusal reach here; the format check plus the
// existing secret refusal keeps arbitrary payloads out.
func goBuildCacheObject(data []byte) bool {
	rest, ok := bytes.CutPrefix(data, []byte("v1\n"))
	if !ok {
		return false
	}
	header := 0
	for i := 0; i < 2; i++ {
		idx := bytes.IndexByte(rest, '\n')
		if idx < 0 {
			return false
		}
		if idx > 4096 {
			return false
		}
		rest = rest[idx+1:]
		header += idx + 1
	}
	return header > 0 && bytes.HasPrefix(rest, []byte("\n"))
}

// builtHostctlBinary is a go build product named hostctl, at the repo root or
// any deeper path. Mach-O magic, a regular file, and a 4-byte to 128 MiB size
// are the proof. Build info is not consulted. A text file, a symlink, or any
// other name refuses.
func builtHostctlBinary(full string) bool {
	if filepath.Base(full) != "hostctl" {
		return false
	}
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 4 || info.Size() > 128<<20 {
		return false
	}
	f, err := os.Open(full)
	if err != nil {
		return false
	}
	defer f.Close()
	var magic [4]byte
	n, err := f.Read(magic[:])
	if n != 4 || (err != nil && err != io.EOF) {
		return false
	}
	return machoOrFatMagic(magic[:])
}

// vendoredActionlint is the binary scripts/install-actionlint.sh installs
// under .bin. There is no content proof that an executable is unmodified.
// ponytail: exact name, parent .bin, and ≤ 64 MiB. A hand-edited actionlint
// would be reclaimed; pin a hash in the setup script if that loss matters.
// Text that looks like a secret still refuses. Unreadable or oversized refuses.
func vendoredActionlint(full string) bool {
	if filepath.Base(full) != "actionlint" || filepath.Base(filepath.Dir(full)) != ".bin" {
		return false
	}
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 64<<20 {
		return false
	}
	f, err := os.Open(full)
	if err != nil {
		return false
	}
	defer f.Close()
	prefix := make([]byte, 512)
	n, err := f.Read(prefix)
	if n < 0 || (err != nil && err != io.EOF) {
		return false
	}
	prefix = prefix[:n]
	if bytes.IndexByte(prefix, 0) >= 0 {
		return true
	}
	rest, err := io.ReadAll(io.LimitReader(f, info.Size()))
	if err != nil || int64(n+len(rest)) != info.Size() {
		return false
	}
	return !ignoredTextLooksSecret(append(prefix, rest...))
}

// stagedResourceNode is the desktop runtime's checksummed node binary staged
// at Sources/Resources/node. The live file is a regular Mach-O (~214 MiB),
// not a symlink; symlinks are admitted separately. 256 MiB is the ceiling —
// raise it if the pinned universal binary outgrows that.
func stagedResourceNode(full string) bool {
	if filepath.Base(full) != "node" || filepath.Base(filepath.Dir(full)) != "Resources" {
		return false
	}
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 4 || info.Size() > 256<<20 {
		return false
	}
	f, err := os.Open(full)
	if err != nil {
		return false
	}
	defer f.Close()
	var magic [4]byte
	n, err := f.Read(magic[:])
	if n != 4 || (err != nil && err != io.EOF) {
		return false
	}
	return machoOrFatMagic(magic[:])
}

func machoOrFatMagic(magic []byte) bool {
	if len(magic) < 4 {
		return false
	}
	switch {
	case bytes.Equal(magic[:4], []byte{0xca, 0xfe, 0xba, 0xbe}),
		bytes.Equal(magic[:4], []byte{0xbe, 0xba, 0xfe, 0xca}),
		bytes.Equal(magic[:4], []byte{0xcf, 0xfa, 0xed, 0xfe}),
		bytes.Equal(magic[:4], []byte{0xfe, 0xed, 0xfa, 0xcf}),
		bytes.Equal(magic[:4], []byte{0xce, 0xfa, 0xed, 0xfe}),
		bytes.Equal(magic[:4], []byte{0xfe, 0xed, 0xfa, 0xce}):
		return true
	default:
		return false
	}
}

// versionedVirtualenvComponent matches uv's venv-<version> directory. The
// suffix must start with a digit so a folder named venv-notes stays unique.
func versionedVirtualenvComponent(component string) bool {
	rest, ok := strings.CutPrefix(component, "venv-")
	if !ok {
		rest, ok = strings.CutPrefix(component, ".venv-")
	}
	if !ok || rest == "" {
		return false
	}
	return rest[0] >= '0' && rest[0] <= '9'
}

func versionedVirtualenvRoot(full string) (string, bool) {
	parent := filepath.Dir(full)
	if !versionedVirtualenvComponent(filepath.Base(parent)) {
		return "", false
	}
	return parent, true
}

func versionedVirtualenvRootFile(full string) bool {
	parent, ok := versionedVirtualenvRoot(full)
	if !ok {
		return false
	}
	switch filepath.Base(full) {
	case "pyvenv.cfg":
		return virtualenvConfig(full)
	case ".lock":
		return versionedVirtualenvProven(parent) && venvLockFile(full)
	case ".gitignore":
		return versionedVirtualenvProven(parent) && venvGitignore(full)
	case "CACHEDIR.TAG":
		return versionedVirtualenvProven(parent) && venvCacheDirTag(full)
	default:
		return false
	}
}

func boundedRegular(full string, maxSize int64) ([]byte, bool) {
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > maxSize {
		return nil, false
	}
	data, err := os.ReadFile(full)
	if err != nil || int64(len(data)) != info.Size() {
		return nil, false
	}
	return data, true
}

func venvLockFile(full string) bool {
	data, ok := boundedRegular(full, 4<<10)
	if !ok {
		return false
	}
	for _, b := range data {
		if b != ' ' && b != '\t' && b != '\r' && b != '\n' && (b < '0' || b > '9') {
			return false
		}
	}
	return true
}

// pyvenvConfigKeys are the keys CPython's venv and uv write. Any other key
// refuses the file, the same way local.properties refuses an API key.
var pyvenvConfigKeys = map[string]struct{}{
	"home": {}, "include-system-site-packages": {}, "version": {}, "version_info": {},
	"executable": {}, "command": {}, "prompt": {}, "implementation": {}, "uv": {},
	"base-prefix": {}, "base-exec-prefix": {}, "base-executable": {},
}

func virtualenvConfig(full string) bool {
	data, ok := boundedRegular(full, 64<<10)
	if !ok {
		return false
	}
	seen := false
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, _, found := strings.Cut(line, "=")
		if !found {
			return false
		}
		if _, ok := pyvenvConfigKeys[strings.TrimSpace(key)]; !ok {
			return false
		}
		seen = true
	}
	return seen
}

func venvGitignore(full string) bool {
	data, ok := boundedRegular(full, 64)
	if !ok {
		return false
	}
	return strings.TrimSpace(string(data)) == "*"
}

const cacheDirTagSignature = "Signature: 8a477f597d28d172789f06886806bc55"

func venvCacheDirTag(full string) bool {
	data, ok := boundedRegular(full, 4<<10)
	if !ok {
		return false
	}
	seen := false
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if seen || line != cacheDirTagSignature {
			return false
		}
		seen = true
	}
	return seen
}

func versionedVirtualenvBin(rel string) bool {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(rel)), "/")
	return len(parts) >= 2 && parts[len(parts)-1] == "bin" && versionedVirtualenvComponent(parts[len(parts)-2])
}

func versionedVirtualenvLib(rel string) bool {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(rel)), "/")
	return len(parts) >= 2 && parts[len(parts)-1] == "lib" && versionedVirtualenvComponent(parts[len(parts)-2])
}

func versionedVirtualenvBinFile(full string) bool {
	dir := filepath.Dir(full)
	// ponytail: any regular file directly in bin/, up to 1 MiB, once pyvenv.cfg
	// proves the parent. A unique note dropped there would be reclaimed;
	// switch to an extension allowlist if that shows up. Secret-shaped text still refuses.
	if filepath.Base(dir) != "bin" || !versionedVirtualenvProven(filepath.Dir(dir)) {
		return false
	}
	data, ok := boundedRegular(full, 1<<20)
	if !ok {
		return false
	}
	return !ignoredTextLooksSecret(data)
}

func ignoredTextLooksSecret(data []byte) bool {
	lower := bytes.ToLower(data)
	if bytes.Contains(lower, []byte("private key")) {
		return true
	}
	for _, line := range bytes.Split(lower, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		for _, needle := range []string{"api_key=", "api_secret=", "password=", "secret_key="} {
			if bytes.Contains(line, []byte(needle)) {
				return true
			}
		}
	}
	return false
}

func admitVersionedVirtualenv(ctx context.Context, repo, root string, allow ignoredCopyAllowance) model.ApplySafety {
	if err := ctx.Err(); err != nil {
		return unsafeApply("credential_probe_partial", fmt.Sprintf("versioned virtualenv %q could not be examined: %v", root, err))
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return unsafeApply("credential_probe_partial", fmt.Sprintf("versioned virtualenv %q could not be examined: %v", root, err))
	}
	relRoot, err := filepath.Rel(repo, root)
	if err != nil {
		return unsafeApply("credential_probe_partial", err.Error())
	}
	relRoot = filepath.ToSlash(relRoot)
	if err := ctx.Err(); err != nil {
		return unsafeApply("credential_probe_partial", fmt.Sprintf("versioned virtualenv %q could not be examined: %v", root, err))
	}
	if !versionedVirtualenvProven(root) {
		return unsafeApply("ignored_content_not_allowlisted", fmt.Sprintf("ignored path %q is not a known generated artifact", relRoot))
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return unsafeApply("credential_probe_partial", fmt.Sprintf("versioned virtualenv %q could not be examined: %v", root, err))
		}
		rel := relRoot + "/" + entry.Name()
		if model.IgnoredSalvage(ctx).DiscardDisposable && entry.IsDir() && ignoredCredentialMarker(rel) != "" {
			if verdict := probeIgnoredParentContext(ctx, repo, rel, allow); !verdict.Safe {
				return verdict
			}
			continue
		}
		if model.IgnoredSalvage(ctx).DiscardDisposable && !entry.IsDir() && (ignoredCredentialMarker(rel) != "" || entry.Type()&fs.ModeSymlink != 0) && allow.covers(rel) {
			continue
		}
		if marker := ignoredCredentialMarker(rel); marker != "" {
			return unsafeApply("ignored_credential_marker", fmt.Sprintf("ignored path %q matches credential marker %q", rel, marker))
		}
		full := filepath.Join(root, entry.Name())
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			continue
		case entry.IsDir():
			if entry.Name() != "bin" && entry.Name() != "lib" {
				return unsafeApply("ignored_content_not_allowlisted", fmt.Sprintf("ignored path %q is not a known generated artifact", rel))
			}
			var verdict model.ApplySafety
			if entry.Name() == "bin" {
				verdict = admitVersionedVirtualenvBin(ctx, repo, full, allow)
			} else {
				verdict = probeIgnoredDirectoryAllowing(ctx, repo, full, allow)
			}
			if !verdict.Safe {
				return verdict
			}
		case entry.Type().IsRegular():
			if !generatedToolArtifact(full) {
				return unsafeApply("ignored_content_not_allowlisted", fmt.Sprintf("ignored path %q is not a known generated artifact", rel))
			}
		default:
			return unsafeApply("credential_probe_partial", fmt.Sprintf("ignored path %q is not a regular file, directory, or symlink", rel))
		}
	}
	return safeApply()
}

func admitVersionedVirtualenvBin(ctx context.Context, repo, binPath string, allowances ...ignoredCopyAllowance) model.ApplySafety {
	var allow ignoredCopyAllowance
	if len(allowances) > 0 {
		allow = allowances[0]
	}
	if err := ctx.Err(); err != nil {
		return unsafeApply("credential_probe_partial", fmt.Sprintf("versioned virtualenv bin %q could not be examined: %v", binPath, err))
	}
	relBin, err := filepath.Rel(repo, binPath)
	if err != nil {
		return unsafeApply("credential_probe_partial", err.Error())
	}
	relBin = filepath.ToSlash(relBin)
	if !versionedVirtualenvProven(filepath.Dir(binPath)) {
		return unsafeApply("ignored_content_not_allowlisted", fmt.Sprintf("ignored path %q is not a known generated artifact", relBin))
	}
	entries, err := os.ReadDir(binPath)
	if err != nil {
		return unsafeApply("credential_probe_partial", fmt.Sprintf("versioned virtualenv bin %q could not be examined: %v", binPath, err))
	}
	if err := ctx.Err(); err != nil {
		return unsafeApply("credential_probe_partial", fmt.Sprintf("versioned virtualenv bin %q could not be examined: %v", binPath, err))
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return unsafeApply("credential_probe_partial", fmt.Sprintf("versioned virtualenv bin %q could not be examined: %v", binPath, err))
		}
		rel := relBin + "/" + entry.Name()
		if model.IgnoredSalvage(ctx).DiscardDisposable && !entry.IsDir() && (ignoredCredentialMarker(rel) != "" || entry.Type()&fs.ModeSymlink != 0) && allow.covers(rel) {
			continue
		}
		if marker := ignoredCredentialMarker(rel); marker != "" {
			return unsafeApply("ignored_credential_marker", fmt.Sprintf("ignored path %q matches credential marker %q", rel, marker))
		}
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			continue
		case entry.Type().IsRegular():
			if !generatedToolArtifact(filepath.Join(binPath, entry.Name())) {
				return unsafeApply("ignored_content_not_allowlisted", fmt.Sprintf("ignored path %q is not a known generated artifact", rel))
			}
		default:
			return unsafeApply("ignored_content_not_allowlisted", fmt.Sprintf("ignored path %q is not a known generated artifact", rel))
		}
	}
	return safeApply()
}

func versionedVirtualenvProven(root string) bool {
	return versionedVirtualenvComponent(filepath.Base(root)) && virtualenvConfig(filepath.Join(root, "pyvenv.cfg"))
}

// dependencyTreePath distinguishes SDK module and fixture names from secret
// names when an individual path is inspected. Directory probes are shallow.
func dependencyTreePath(path string) bool {
	components := strings.Split(filepath.ToSlash(filepath.Clean(path)), "/")
	for index, component := range components {
		if component == ".venv" || component == "venv" || component == ".openapi-venv" || component == "node_modules" || component == "site-packages" {
			return true
		}
		// SwiftPM keeps its dependency store in `.build/checkouts` (working
		// trees) and `.build/repositories` (the bare mirrors it clones them
		// from). Both are the same thing as node_modules, under names generic
		// enough that they are only recognised in that position.
		if index > 0 && components[index-1] == ".build" && (component == "checkouts" || component == "repositories") {
			return true
		}
		if component == ".build" {
			return true
		}
	}
	return false
}

func credentialMarker(path string) string {
	return credentialMarkerWithDependencyPolicy(path, false)
}

// packagedNodeModulesDotenv is node_modules/<pkg>/.env (dotenv-cli ships one),
// not a secret dropped at the node_modules root. Store-root .env / .npmrc still veto.
func packagedNodeModulesDotenv(components []string, index int, lower string) bool {
	if lower != ".env" && !strings.HasPrefix(lower, ".env.") {
		return false
	}
	if index == 0 {
		return false
	}
	for i := 0; i < index; i++ {
		if components[i] == "node_modules" {
			return components[index-1] != "node_modules"
		}
	}
	return false
}

// ignoredCredentialMarker matches high-confidence basenames. Generic module
// names and certificate fixtures remain exempt in dependency stores.
func ignoredCredentialMarker(path string) string {
	return credentialMarkerWithDependencyPolicy(path, dependencyTreePath(path))
}

func credentialMarkerWithDependencyPolicy(path string, dependency bool) string {
	components := strings.Split(filepath.ToSlash(filepath.Clean(path)), "/")
	for index, component := range components {
		if compiledApplicationBundlePath(strings.Join(components[:index+1], "/")) {
			return ""
		}
		lower := strings.ToLower(component)
		if dependency && (lower == "credentials" || lower == "secrets") {
			continue
		}
		if dependency && (lower == "googleservice-info.plist" || lower == "google-services.json") {
			continue
		}
		if _, ok := credentialMarkerNames[lower]; ok {
			if packagedNodeModulesDotenv(components, index, lower) {
				continue
			}
			return component
		}
		// ".<profile>.env" (for example ".dev.env") carries the same secrets as
		// ".env.<profile>". Undotted "*.env" names are left to other rules:
		// Flutter writes ephemeral/flutter_native_integration.env on every build.
		if strings.HasPrefix(lower, ".env.") || (len(lower) > len(".env")+1 && strings.HasPrefix(lower, ".") && strings.HasSuffix(lower, ".env")) {
			if packagedNodeModulesDotenv(components, index, lower) {
				continue
			}
			return component
		}
		if dependency {
			// Dependency stores ship CA bundles, test certificates and fixture
			// keys under these suffixes. High-confidence exact names above still
			// block, including .env, id_rsa and credentials.json.
			continue
		}
		for _, suffix := range credentialMarkerSuffixes {
			if strings.HasSuffix(lower, suffix) {
				return component
			}
		}
	}
	return ""
}

func compiledApplicationBundlePath(path string) bool {
	components := strings.Split(filepath.ToSlash(filepath.Clean(path)), "/")
	underBuild := false
	for _, component := range components {
		if component == ".build" || component == "build" || component == "DerivedData" {
			underBuild = true
		}
		lower := strings.ToLower(component)
		if underBuild && (strings.HasSuffix(lower, ".app") || strings.HasSuffix(lower, ".bundle")) {
			return true
		}
	}
	return false
}

func permissionDiagnostic(stderr []byte, err error) bool {
	message := strings.ToLower(string(stderr))
	if err != nil {
		message += " " + strings.ToLower(err.Error())
	}
	return strings.Contains(message, "permission denied") || strings.Contains(message, "operation not permitted")
}

func unsafeApply(code, detail string) model.ApplySafety {
	return model.ApplySafety{Safe: false, Code: code, Detail: detail}
}

// ProbeOpenHandles is the open-handle and cwd gate alone, for a target whose
// content safety another authority already established (a retained recovery
// or an artifact inside one). Unknown fails closed, as in every probe here.
func (a *Adapter) ProbeOpenHandles(ctx context.Context, path string, directory bool) model.ApplySafety {
	return a.probeOpenHandlesContext(ctx, path, directory)
}
