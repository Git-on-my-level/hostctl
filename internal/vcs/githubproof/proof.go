package githubproof

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
)

var repositoryPart = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// The GitHub adapter accepts credential-free effective GitHub fetch identities.
// Enterprise/custom hosts are unsupported and remain visibly unresolved;
// credentials and arbitrary hosts never reach gh or the evidence document.
func Repository(remote string) (string, bool) {
	var path string
	if strings.HasPrefix(remote, "git@github.com:") {
		path = strings.TrimPrefix(remote, "git@github.com:")
	} else {
		u, err := url.Parse(remote)
		if err != nil || u.Host != "github.com" || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "ssh") {
			return "", false
		}
		if u.User != nil && (u.Scheme != "ssh" || u.User.String() != "git") {
			return "", false
		}
		path = strings.TrimPrefix(u.Path, "/")
	}
	path = strings.TrimSuffix(path, ".git")
	if !validRepository(path) {
		return "", false
	}
	return path, true
}

func validRepository(repo string) bool {
	parts := strings.Split(repo, "/")
	return len(parts) == 2 &&
		repositoryPart.MatchString(parts[0]) && repositoryPart.MatchString(parts[1]) &&
		parts[0] != "." && parts[0] != ".." && parts[1] != "." && parts[1] != ".."
}

type PullRequest struct {
	Number   int    `json:"number"`
	State    string `json:"state"`
	MergedAt string `json:"merged_at"`
	MergeSHA string `json:"merge_commit_sha"`
	HeadSHA  string `json:"head_sha"`
}

func PullRequests(ctx context.Context, repo, head string) ([]PullRequest, error) {
	if !validRepository(repo) || !objectID(head) {
		return nil, errors.New("GitHub metadata request parameters are invalid")
	}
	gh, err := ghPath()
	if err != nil {
		return nil, errors.New("GitHub reader gh is unavailable")
	}
	endpoint := "repos/" + repo + "/commits/" + head + "/pulls?per_page=100"
	// Only metadata enters the bounded output; descriptions, file contents,
	// credentials and mutable title text never enter model evidence.
	// gh writes the HTTP status on stderr and a JSON body on stdout. That body
	// has no trailing newline, so a combined buffer glues the status line onto
	// it and the anchored classifier cannot see it. Both streams share the
	// 256 KiB budget.
	stdout, stderr, err := boundedexec.RunSeparate(ctx, "", append(os.Environ(), "GH_PROMPT_DISABLED=1"), 30*time.Second, 256<<10, gh, "api", "--hostname", "github.com", endpoint, "--jq", "map({number,state,merged_at,merge_commit_sha,head_sha:.head.sha})")
	if err != nil {
		return nil, MetadataReadError(stderr, err, head)
	}
	var proofs []PullRequest
	if err := json.Unmarshal(stdout, &proofs); err != nil || proofs == nil {
		return nil, errors.New("GitHub metadata response invalid")
	}
	if len(proofs) >= 100 {
		return nil, errors.New("GitHub metadata page limit reached; completion coverage is incomplete")
	}
	for _, p := range proofs {
		if p.Number <= 0 || (p.State != "open" && p.State != "closed") || !objectID(p.HeadSHA) {
			return nil, errors.New("GitHub metadata row invalid")
		}
	}
	return proofs, nil
}

var githubCLIHTTPError = regexp.MustCompile(`^gh: (.+) \(HTTP ([45][0-9]{2})\)$`)

// ErrUnknownCommit is the repository's definitive answer that it holds no
// commit with the requested object ID. It is a negative pull-request proof,
// not a failed read: no pull request of that repository, open or merged, can
// have a head that is or contains an object the repository does not have.
// Callers may therefore resolve completion as unresolved (never concluded),
// and must not freeze a verdict as uncertain solely because of it. Every
// other failed read, including any other HTTP 422, stays missing evidence.
var ErrUnknownCommit = errors.New("GitHub metadata read failed: HTTP 422; commit unknown to prescribed repository")

// UnknownCommit reports whether err carries ErrUnknownCommit.
func UnknownCommit(err error) bool { return errors.Is(err, ErrUnknownCommit) }

// Only a finite status and a fixed unknown-commit classification may escape a
// failed read. CLI text, response bodies, headers and credentials remain private.
//
// The unknown-commit classification is deliberately narrow: the reader must
// have exited non-zero, every non-blank stderr line must be a status line,
// and every one must be HTTP 422 with GitHub's exact "No commit found for SHA:
// <head>" message naming the very object ID that was requested. Any other
// 422, any other stderr text, a mixed or conflicting status, another SHA, or a
// non-exit failure is a failed read.
func MetadataReadError(stderr []byte, runErr error, head string) error {
	generic := errors.New("GitHub metadata read failed")
	var exit *exec.ExitError
	if !errors.As(runErr, &exit) || exit.ExitCode() == 0 {
		return generic
	}
	var status string
	unknownCommit := objectID(head)
	for _, line := range strings.Split(string(stderr), "\n") {
		line = strings.TrimRight(line, "\r\t ")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(line) > 1024 {
			// Unclassifiable output can never back the negative proof.
			unknownCommit = false
			continue
		}
		fields := githubCLIHTTPError.FindStringSubmatch(line)
		if len(fields) != 3 {
			// Headers, bodies or any other text beside the status line make
			// the answer ambiguous: it stays an ordinary failed read.
			unknownCommit = false
			continue
		}
		if status != "" && status != fields[2] {
			return generic
		}
		status = fields[2]
		unknownCommit = unknownCommit && status == "422" && fields[1] == "No commit found for SHA: "+head
	}
	if status == "" {
		return generic
	}
	if unknownCommit {
		return ErrUnknownCommit
	}
	return fmt.Errorf("GitHub metadata read failed: HTTP %s", status)
}

// Native supervisors intentionally have a small PATH. Resolve the installed
// reader in standard package-manager locations too, without changing that
// environment or copying credentials into a unit.
func ghPath() (string, error) {
	if path, err := exec.LookPath("gh"); err == nil {
		return path, nil
	}
	for _, path := range []string{"/opt/homebrew/bin/gh", "/usr/local/bin/gh"} {
		if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0111 != 0 {
			return filepath.Clean(path), nil
		}
	}
	return "", errors.New("GitHub reader gh is unavailable")
}

func objectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
