package githubproof

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

// exitError returns a genuine *exec.ExitError, the only failure shape the
// classifier may read gh's stderr for.
func exitError(t *testing.T) error {
	t.Helper()
	err := exec.Command("/bin/sh", "-c", "exit 1").Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("fixture did not produce an exit error: %v", err)
	}
	return err
}

// Only GitHub's definitive "no such commit" answer for the requested object
// is a negative proof. Every other failure stays a failed read.
func TestMetadataReadErrorUnknownCommitIsNarrow(t *testing.T) {
	head := strings.Repeat("a", 40)
	exit := exitError(t)
	for _, tc := range []struct {
		name    string
		stderr  string
		runErr  error
		head    string
		unknown bool
		want    string
	}{
		{name: "422 no commit for requested sha", stderr: "gh: No commit found for SHA: " + head + " (HTTP 422)\n", runErr: exit, head: head, unknown: true, want: ErrUnknownCommit.Error()},
		{name: "422 no commit sha256 object", stderr: "gh: No commit found for SHA: " + strings.Repeat("c", 64) + " (HTTP 422)\r\n", runErr: exit, head: strings.Repeat("c", 64), unknown: true, want: ErrUnknownCommit.Error()},
		{name: "422 other message", stderr: "gh: Validation Failed (HTTP 422)\n", runErr: exit, head: head, want: "GitHub metadata read failed: HTTP 422"},
		{name: "422 no commit for other sha", stderr: "gh: No commit found for SHA: " + strings.Repeat("b", 40) + " (HTTP 422)\n", runErr: exit, head: head, want: "GitHub metadata read failed: HTTP 422"},
		{name: "422 no commit abbreviated sha", stderr: "gh: No commit found for SHA: aaaaaaa (HTTP 422)\n", runErr: exit, head: head, want: "GitHub metadata read failed: HTTP 422"},
		{name: "422 no commit mixed with other 422", stderr: "gh: No commit found for SHA: " + head + " (HTTP 422)\ngh: Validation Failed (HTTP 422)\n", runErr: exit, head: head, want: "GitHub metadata read failed: HTTP 422"},
		{name: "422 no commit with invalid requested head", stderr: "gh: No commit found for SHA: main (HTTP 422)\n", runErr: exit, head: "main", want: "GitHub metadata read failed: HTTP 422"},
		{name: "404", stderr: "gh: Not Found (HTTP 404)\n", runErr: exit, head: head, want: "GitHub metadata read failed: HTTP 404"},
		{name: "403 rate limit", stderr: "gh: API rate limit exceeded for user ID 1. (HTTP 403)\n", runErr: exit, head: head, want: "GitHub metadata read failed: HTTP 403"},
		{name: "429", stderr: "gh: secondary rate limit (HTTP 429)\n", runErr: exit, head: head, want: "GitHub metadata read failed: HTTP 429"},
		{name: "401 auth", stderr: "gh: Bad credentials (HTTP 401)\n", runErr: exit, head: head, want: "GitHub metadata read failed: HTTP 401"},
		{name: "500", stderr: "gh: server error (HTTP 500)\n", runErr: exit, head: head, want: "GitHub metadata read failed: HTTP 500"},
		{name: "502", stderr: "gh: bad gateway (HTTP 502)\n", runErr: exit, head: head, want: "GitHub metadata read failed: HTTP 502"},
		{name: "conflicting statuses", stderr: "gh: No commit found for SHA: " + head + " (HTTP 422)\ngh: server error (HTTP 500)\n", runErr: exit, head: head, want: "GitHub metadata read failed"},
		// Only blank lines may accompany the status line; any other stderr
		// text disqualifies the negative proof but keeps the ordinary status.
		{name: "422 no commit with leading blank lines", stderr: "\n \r\n\t\ngh: No commit found for SHA: " + head + " (HTTP 422)\n\n", runErr: exit, head: head, unknown: true, want: ErrUnknownCommit.Error()},
		{name: "422 no commit plus header dump", stderr: "gh: No commit found for SHA: " + head + " (HTTP 422)\nHTTP/2.0 401 Unauthorized\nAuthorization: Bearer secret\n", runErr: exit, head: head, want: "GitHub metadata read failed: HTTP 422"},
		{name: "422 no commit plus embedded CLI text", stderr: "{\"message\":\"gh: denied (HTTP 403)\"}\ngh: No commit found for SHA: " + head + " (HTTP 422)\n", runErr: exit, head: head, want: "GitHub metadata read failed: HTTP 422"},
		{name: "422 no commit plus trailing arbitrary line", stderr: "gh: No commit found for SHA: " + head + " (HTTP 422)\nsomething else happened\n", runErr: exit, head: head, want: "GitHub metadata read failed: HTTP 422"},
		{name: "422 no commit plus overlong line", stderr: "gh: No commit found for SHA: " + head + " (HTTP 422)\n" + strings.Repeat("x", 1025) + "\n", runErr: exit, head: head, want: "GitHub metadata read failed: HTTP 422"},
		{name: "empty stderr", stderr: "", runErr: exit, head: head, want: "GitHub metadata read failed"},
		{name: "transport failure", stderr: "error connecting to api.github.com\n", runErr: exit, head: head, want: "GitHub metadata read failed"},
		{name: "non-gh failure with no-commit text", stderr: "gh: No commit found for SHA: " + head + " (HTTP 422)\n", runErr: errors.New("reader failed"), head: head, want: "GitHub metadata read failed"},
		{name: "timeout with no-commit text", stderr: "gh: No commit found for SHA: " + head + " (HTTP 422)\n", runErr: context.DeadlineExceeded, head: head, want: "GitHub metadata read failed"},
		{name: "nil run error", stderr: "gh: No commit found for SHA: " + head + " (HTTP 422)\n", runErr: nil, head: head, want: "GitHub metadata read failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := MetadataReadError([]byte(tc.stderr), tc.runErr, tc.head)
			if err == nil {
				t.Fatal("failed read classified as success")
			}
			if err.Error() != tc.want {
				t.Fatalf("message = %q, want %q", err.Error(), tc.want)
			}
			if UnknownCommit(err) != tc.unknown {
				t.Fatalf("UnknownCommit = %v, want %v", UnknownCommit(err), tc.unknown)
			}
		})
	}
}

// Callers wrap with %w; the sentinel must survive that and must not survive
// string re-wrapping, which would be a silent loss of the negative proof.
func TestUnknownCommitSurvivesErrorWrapping(t *testing.T) {
	if !UnknownCommit(fmt.Errorf("context: %w", ErrUnknownCommit)) {
		t.Fatal("%w wrapping lost the negative proof")
	}
	if UnknownCommit(errors.New(ErrUnknownCommit.Error())) {
		t.Fatal("an equal message without the sentinel must not count as the negative proof")
	}
	if UnknownCommit(nil) {
		t.Fatal("nil is not a negative proof")
	}
}

func TestPullRequestsRejectsInvalidRepoOrHead(t *testing.T) {
	validOID := strings.Repeat("a", 40)
	cases := [][2]string{
		{"../evil", validOID},
		{"owner/repo?x=1", validOID},
		{"owner/..", validOID},
		{"owner/repo", "not-a-sha"},
		{"owner/repo", strings.Repeat("g", 40)},
	}
	for _, tc := range cases {
		if _, err := PullRequests(context.Background(), tc[0], tc[1]); err == nil || !strings.Contains(err.Error(), "invalid") {
			t.Fatalf("PullRequests(%q, %q) = %v, want invalid parameters error", tc[0], tc[1], err)
		}
	}
}
