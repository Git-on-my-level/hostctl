package judgment

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/vcs/githubproof"
)

func TestGitHubMetadataReadDiagnosticsRemainFailedAndSanitized(t *testing.T) {
	secret := "ghp_" + strings.Repeat("s", 64)
	for _, tc := range []struct {
		name, output, want string
	}{
		{"unknown_commit", "gh: No commit found for SHA: " + strings.Repeat("a", 40) + " (HTTP 422)\n", "GitHub metadata read failed: HTTP 422; commit unknown to prescribed repository"},
		{"other_422", "gh: Validation Failed (HTTP 422)\n", "GitHub metadata read failed: HTTP 422"},
		{"401", "gh: Bad credentials (HTTP 401)\n", "GitHub metadata read failed: HTTP 401"},
		{"403", "gh: Resource not accessible (HTTP 403)\n", "GitHub metadata read failed: HTTP 403"},
		{"429", "gh: secondary rate limit (HTTP 429)\n", "GitHub metadata read failed: HTTP 429"},
		{"500", "gh: server error (HTTP 500)\n", "GitHub metadata read failed: HTTP 500"},
		{"502", "gh: bad gateway (HTTP 502)\r\n", "GitHub metadata read failed: HTTP 502"},
		{"503", "gh: unavailable (HTTP 503)\n", "GitHub metadata read failed: HTTP 503"},
		{"malicious_message", "gh: " + secret + " arbitrary payload (HTTP 403)\n", "GitHub metadata read failed: HTTP 403"},
		// The unknown-commit answer must name the exact requested object ID;
		// anything else after the prefix is an ordinary 422 failed read.
		{"malicious_unknown_commit", "gh: No commit found for SHA: " + secret + " (HTTP 422)\n", "GitHub metadata read failed: HTTP 422"},
		{"unknown_commit_other_sha", "gh: No commit found for SHA: " + strings.Repeat("b", 40) + " (HTTP 422)\n", "GitHub metadata read failed: HTTP 422"},
		{"unknown_commit_mixed_422", "gh: No commit found for SHA: " + strings.Repeat("a", 40) + " (HTTP 422)\ngh: Validation Failed (HTTP 422)\n", "GitHub metadata read failed: HTTP 422"},
		{"body_and_header", "Authorization: Bearer " + secret + "\nHTTP/2.0 401\n{\"message\":\"" + secret + "\"}\n", "GitHub metadata read failed"},
		{"embedded_cli_text", "{\"message\":\"gh: " + secret + " (HTTP 403)\"}\n", "GitHub metadata read failed"},
		{"conflicting_statuses", "gh: denied (HTTP 401)\ngh: denied (HTTP 403)\n", "GitHub metadata read failed"},
		{"overlong_line", "gh: " + strings.Repeat("x", 1024) + secret + " (HTTP 403)\n", "GitHub metadata read failed"},
		{"invalid_status", "gh: " + secret + " (HTTP 999)\n", "GitHub metadata read failed"},
		{"success_status_on_failure", "gh: " + secret + " (HTTP 200)\n", "GitHub metadata read failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			fixture := filepath.Join(dir, "error.txt")
			if err := os.WriteFile(fixture, []byte(tc.output), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GH_DIAGNOSTIC_FIXTURE", fixture)
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\n/bin/cat \"$GH_DIAGNOSTIC_FIXTURE\" >&2\nexit 1\n"), 0700); err != nil {
				t.Fatal(err)
			}
			proofs, err := githubPullRequests(context.Background(), "owner/repo", strings.Repeat("a", 40))
			if err == nil || proofs != nil {
				t.Fatal("failed metadata read returned PR success")
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatal("diagnostic leaked secret fixture")
			}
			if err.Error() != tc.want {
				t.Fatalf("diagnostic mismatch: %q", err.Error())
			}
			if githubproof.UnknownCommit(err) != (tc.name == "unknown_commit") {
				t.Fatalf("unknown-commit classification = %v", githubproof.UnknownCommit(err))
			}
		})
	}
}

func TestGitHubMetadataReadDiagnosticsDoNotClassifyNonExitFailures(t *testing.T) {
	stderr := []byte("gh: No commit found for SHA: private (HTTP 422)\n")
	for _, err := range []error{nil, context.DeadlineExceeded, context.Canceled, boundedexec.ErrOutputLimit, errors.New("reader failed")} {
		if got := githubproof.MetadataReadError(stderr, err, strings.Repeat("a", 40)).Error(); got != "GitHub metadata read failed" {
			t.Fatalf("non-exit failure received HTTP classification: %q", got)
		}
	}
}

// gh prints a JSON error body on stdout, often with no trailing newline, and
// the status line on stderr. Classification has to read stderr after the
// streams have stayed distinct.
func TestGitHubMetadataReadClassifiesSeparatedStreams(t *testing.T) {
	sha := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name, stdout, stderr, want string
	}{
		{
			name:   "json_body_without_newline",
			stdout: `{"message":"No commit found for SHA: ` + sha + `","documentation_url":"https://docs.github.com","status":"422"}`,
			stderr: "gh: No commit found for SHA: " + sha + " (HTTP 422)\n",
			want:   "GitHub metadata read failed: HTTP 422; commit unknown to prescribed repository",
		},
		{
			name:   "empty_stdout_validation_failed",
			stdout: "",
			stderr: "gh: Validation Failed (HTTP 422)\n",
			want:   "GitHub metadata read failed: HTTP 422",
		},
		{
			name:   "non_status_resolve_failure",
			stdout: "",
			stderr: "gh: Could not resolve host (HTTP 000)\n",
			want:   "GitHub metadata read failed",
		},
		{
			name:   "no_status",
			stdout: "",
			stderr: "gh: Could not resolve host\n",
			want:   "GitHub metadata read failed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			stdoutPath := filepath.Join(dir, "stdout.txt")
			stderrPath := filepath.Join(dir, "stderr.txt")
			if err := os.WriteFile(stdoutPath, []byte(tc.stdout), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(stderrPath, []byte(tc.stderr), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GH_STDOUT_FIXTURE", stdoutPath)
			t.Setenv("GH_STDERR_FIXTURE", stderrPath)
			script := "#!/bin/sh\n/bin/cat \"$GH_STDOUT_FIXTURE\"\n/bin/cat \"$GH_STDERR_FIXTURE\" >&2\nexit 1\n"
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			proofs, err := githubPullRequests(context.Background(), "owner/repo", sha)
			if err == nil || proofs != nil {
				t.Fatal("failed metadata read returned PR success")
			}
			if err.Error() != tc.want {
				t.Fatalf("diagnostic mismatch: %q", err.Error())
			}
		})
	}
}
