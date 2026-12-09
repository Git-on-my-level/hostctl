package githubproof

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

// A 422 from the commits lookup is not examined here. Open requests are a
// separate read: an exact fork head, a head that contains the candidate, and
// a failed or truncated read must not collapse into "no request".
func TestExamineOpenRequestsSeesForkHeads(t *testing.T) {
	head := strings.Repeat("a", 40)
	fork := strings.Repeat("b", 40)
	repo := "owner/repo"
	for _, tc := range []struct {
		name     string
		open     string
		commits  string
		ancestor func(string) (bool, error)
		number   int
		absent   bool
		wantErr  bool
	}{
		{
			name:   "exact fork head",
			open:   `[{"number":7,"state":"open","head_sha":"` + head + `"}]`,
			number: 7,
			ancestor: func(string) (bool, error) {
				t.Fatal("exact head does not need ancestry")
				return false, nil
			},
		},
		{
			name:     "local ancestry contains",
			open:     `[{"number":8,"state":"open","head_sha":"` + fork + `"}]`,
			number:   8,
			ancestor: func(string) (bool, error) { return true, nil },
		},
		{
			name:     "missing object contained in fork commit list",
			open:     `[{"number":9,"state":"open","head_sha":"` + fork + `"}]`,
			commits:  `["` + head + `"]`,
			number:   9,
			ancestor: func(string) (bool, error) { return false, errors.New("object missing") },
		},
		{
			name:     "missing object absent from fork commit list",
			open:     `[{"number":9,"state":"open","head_sha":"` + fork + `"}]`,
			commits:  `[]`,
			absent:   true,
			ancestor: func(string) (bool, error) { return false, errors.New("object missing") },
		},
		{
			name:   "present head does not contain",
			open:   `[{"number":4,"state":"open","head_sha":"` + fork + `"}]`,
			absent: true,
			ancestor: func(got string) (bool, error) {
				if got != fork {
					t.Fatalf("ancestry head = %s", got)
				}
				return false, nil
			},
		},
		{
			name:   "no open requests",
			open:   `[]`,
			absent: true,
			ancestor: func(string) (bool, error) {
				t.Fatal("empty open list does not need ancestry")
				return false, nil
			},
		},
		{name: "open list failed", open: "fail", wantErr: true, ancestor: func(string) (bool, error) { return false, nil }},
		{name: "full open page is incomplete", open: openPage(100), wantErr: true, ancestor: func(string) (bool, error) { return false, nil }},
		{name: "closed row is invalid", open: `[{"number":1,"state":"closed","head_sha":"` + fork + `"}]`, wantErr: true, ancestor: func(string) (bool, error) { return false, nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installExamineGH(t, tc.open, tc.commits)
			number, absent, err := ExamineOpenRequests(context.Background(), repo, head, tc.ancestor)
			if tc.wantErr {
				if err == nil || absent || number != 0 {
					t.Fatalf("examination collapsed a failed read: number=%d absent=%v err=%v", number, absent, err)
				}
				return
			}
			if err != nil || number != tc.number || absent != tc.absent {
				t.Fatalf("number=%d absent=%v err=%v, want number=%d absent=%v", number, absent, err, tc.number, tc.absent)
			}
		})
	}
}

func openPage(n int) string {
	var b strings.Builder
	b.WriteByte('[')
	for i := 1; i <= n; i++ {
		if i > 1 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"number":%d,"state":"open","head_sha":"%s"}`, i, strings.Repeat("b", 40))
	}
	b.WriteByte(']')
	return b.String()
}

func installExamineGH(t *testing.T, openBody, commitsBody string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if commitsBody == "" {
		commitsBody = "[]"
	}
	if openBody == "fail" {
		t.Setenv("GH_OPEN_FAIL_EXAM", "1")
		openBody = "[]"
	} else {
		t.Setenv("GH_OPEN_FAIL_EXAM", "0")
	}
	if err := os.WriteFile(filepath.Join(dir, "open.json"), []byte(openBody), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "commits.json"), []byte(commitsBody), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_OPEN_BODY", filepath.Join(dir, "open.json"))
	t.Setenv("GH_COMMITS_BODY", filepath.Join(dir, "commits.json"))
	script := `#!/bin/sh
endpoint=
for arg in "$@"; do
  case "$arg" in
    repos/*) endpoint="$arg" ;;
  esac
done
# Shell-builtin matching: the fixture PATH holds only gh, and grep's
# location differs between hosts.
match() { case "$endpoint" in $1) return 0 ;; esac; return 1; }
if match '*/pulls/*/commits*'; then
  /bin/cat "$GH_COMMITS_BODY"
  exit 0
fi
	if match '*state=open*'; then
  if [ "$GH_OPEN_FAIL_EXAM" = 1 ]; then
    /bin/echo 'gh: unavailable (HTTP 503)' >&2
    exit 1
  fi
  /bin/cat "$GH_OPEN_BODY"
  exit 0
fi
/bin/echo 'gh: Not Found (HTTP 404)' >&2
exit 1
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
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
