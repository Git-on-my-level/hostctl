package judgment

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

	"hostctl/internal/boundedexec"
)

// collectCompletion proves either default-branch delivery or exact live pushed
// preservation. Both still require local-content, idle, and activity gates.
// This runs only from the explicit writable judge, never from admission/apply.
func collectCompletion(ctx context.Context, path string, e *Evidence) {
	collectCompletionWith(ctx, path, "origin", e, git, githubPullRequests)
}

func collectCompletionWith(ctx context.Context, path, remote string, e *Evidence, readGit func(context.Context, string, ...string) (string, error), readPulls func(context.Context, string, string) ([]pullRequestProof, error)) {
	collectCompletionOpts(ctx, path, remote, e, readGit, readPulls, CompletionOptions{PatchEquivalence: true, GitHubPulls: true})
}

func collectCompletionOpts(ctx context.Context, path, remote string, e *Evidence, readGit func(context.Context, string, ...string) (string, error), readPulls func(context.Context, string, string) ([]pullRequestProof, error), opts CompletionOptions) {
	e.Completion = "unresolved"
	e.CompletionReason = "HEAD is not in the live prescribed remote default branch and no supported concluded-work proof is available"
	advertised, err := readGit(ctx, path, "ls-remote", "--symref", "--quiet", remote, "refs/heads/*", "HEAD")
	if err != nil {
		e.Problem = "prescribed remote default branch evidence unavailable"
		return
	}
	var defaultRef, defaultHead string
	for _, line := range strings.Split(advertised, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[0] == "ref:" && fields[2] == "HEAD" && strings.HasPrefix(fields[1], "refs/heads/") {
			defaultRef = fields[1]
		}
		if len(fields) == 2 && fields[1] == "HEAD" && objectID(fields[0]) {
			defaultHead = fields[0]
		}
	}
	if defaultRef == "" || defaultHead == "" {
		e.Problem = "prescribed remote did not identify a live default branch"
		return
	}
	// An exact live pushed branch preserves this HEAD even when the default
	// branch has not incorporated it. Idle/claim and local-content gates remain.
	for _, line := range strings.Split(advertised, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == e.Head && strings.HasPrefix(fields[1], "refs/heads/") {
			e.Completion = "concluded"
			e.CompletionReason = "HEAD exactly equals a live prescribed remote branch"
			e.RemoteEvidence = append(e.RemoteEvidence, fmt.Sprintf("%s exact pushed branch %s preserves HEAD %s", remote, fields[1], e.Head))
			return
		}
	}
	// Resolving the live tip locally prevents a cached default branch from
	// satisfying completion after a remote movement or failed fetch.
	contained, err := ancestorWith(ctx, path, e.Head, defaultHead, readGit)
	if err != nil {
		e.Problem = "live prescribed remote default branch ancestry unavailable"
		return
	}
	if contained {
		e.Completion = "concluded"
		e.CompletionReason = "HEAD is contained in the live prescribed remote default branch"
		e.RemoteEvidence = append(e.RemoteEvidence, fmt.Sprintf("%s default branch %s %s contains %s", remote, defaultRef, defaultHead, e.Head))
		return
	}
	// History patch IDs do not prove delivery at the current tip: they ignore
	// whitespace, skip merge resolutions, and survive reverts. Conservatively
	// admit rewritten history only when the complete trees are byte-identical.
	if opts.PatchEquivalence {
		equivalent, citation, err := tipTreeEquivalent(ctx, path, remote, defaultRef, defaultHead, e.Head, readGit)
		if err != nil {
			e.Problem = "live default branch tip-tree evidence unavailable: " + err.Error()
			return
		}
		if equivalent {
			e.Completion = "concluded"
			e.CompletionReason = "HEAD tree is identical to the live prescribed remote default branch tip tree"
			e.RemoteEvidence = append(e.RemoteEvidence, citation)
			return
		}
	}
	remoteURL, err := readGit(ctx, path, "remote", "get-url", remote)
	if err != nil {
		e.Problem = "prescribed remote identity unavailable"
		return
	}
	repo, supported := githubRepository(remoteURL)
	if !supported || !opts.GitHubPulls {
		return
	}
	proofs, err := readPulls(ctx, repo, e.Head)
	if err != nil {
		e.Problem = "prescribed remote pull request evidence unavailable: " + err.Error()
		return
	}
	// An open exact-head task vetoes completion even if a historical merged
	// pull request happens to share its head.
	for _, p := range proofs {
		if p.State != "open" {
			continue
		}
		matches := p.HeadSHA == e.Head
		if !matches {
			matches, err = ancestorWith(ctx, path, e.Head, p.HeadSHA, readGit)
			if err != nil {
				e.Problem = "open pull request head ancestry unavailable"
				return
			}
		}
		if matches {
			e.Completion = "open"
			e.CompletionReason = fmt.Sprintf("prescribed remote pull request %s#%d is open at HEAD", repo, p.Number)
			return
		}
	}
	for _, p := range proofs {
		if p.State != "closed" || p.MergedAt == "" || !objectID(p.MergeSHA) || p.HeadSHA != e.Head {
			continue
		}
		if _, err := time.Parse(time.RFC3339, p.MergedAt); err != nil {
			continue
		}
		// A squash/rebase merge preserves the change, but not the original commits.
		// Require a head that preserves the candidate to remain advertised separately.
		ref := fmt.Sprintf("refs/pull/%d/head", p.Number)
		advertised, err := readGit(ctx, path, "ls-remote", "--quiet", remote, ref)
		if err != nil {
			e.Problem = "merged pull request head advertisement unavailable"
			return
		}
		fields := strings.Fields(advertised)
		if len(fields) != 2 || fields[0] != p.HeadSHA || fields[1] != ref {
			continue
		}
		merged, err := ancestorWith(ctx, path, p.MergeSHA, defaultHead, readGit)
		if err != nil {
			e.Problem = "merged pull request ancestry unavailable"
			return
		}
		if !merged {
			continue
		}
		equal, _, err := tipTreeEquivalent(ctx, path, remote, defaultRef, defaultHead, e.Head, readGit)
		if err != nil {
			e.Problem = "merged pull request tip-tree evidence unavailable: " + err.Error()
			return
		}
		if !equal {
			continue
		}
		e.Completion = "concluded"
		e.CompletionReason = "exact HEAD is preserved by a merged pull request and its tree equals the live default tip"
		e.RemoteEvidence = append(e.RemoteEvidence, fmt.Sprintf("%s merged pull request %s#%d exact head %s advertised via %s equals candidate HEAD %s; tip tree identical; merge %s contained in %s %s; merged_at %s", remote, repo, p.Number, p.HeadSHA, ref, e.Head, p.MergeSHA, defaultRef, defaultHead, p.MergedAt))
		return
	}
	e.CompletionReason = "no merged pull request with exact advertised HEAD, preserved merge, and identical live tip tree"
}

// tipTreeEquivalent deliberately requires whole-tree equality rather than
// inferring patch inclusion. Extra tip edits may retain a delivered tree; a
// revert, whitespace difference, or unique merge resolution cannot pass.
func tipTreeEquivalent(ctx context.Context, path, remote, defaultRef, defaultHead, head string, readGit func(context.Context, string, ...string) (string, error)) (bool, string, error) {
	if !objectID(defaultHead) || !objectID(head) {
		return false, "", errors.New("invalid Git object identity")
	}
	local, err := readGit(ctx, path, "rev-parse", "--verify", head+"^{tree}")
	if err != nil {
		return false, "", err
	}
	tip, err := readGit(ctx, path, "rev-parse", "--verify", defaultHead+"^{tree}")
	if err != nil {
		return false, "", err
	}
	if !objectID(local) || !objectID(tip) {
		return false, "", errors.New("invalid Git tree identity")
	}
	if local != tip {
		return false, "", nil
	}
	return true, fmt.Sprintf("%s tip-tree equality: HEAD %s and live %s %s have identical tree %s", remote, head, defaultRef, defaultHead, tip), nil
}

func ancestorWith(ctx context.Context, path, head, tip string, readGit func(context.Context, string, ...string) (string, error)) (bool, error) {
	if !objectID(head) || !objectID(tip) {
		return false, errors.New("invalid Git object identity")
	}
	_, err := readGit(ctx, path, "merge-base", "--is-ancestor", head, tip)
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

func objectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

var remoteName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

var repositoryPart = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// The GitHub adapter accepts credential-free effective GitHub fetch identities.
// Enterprise/custom hosts are unsupported and remain visibly unresolved;
// credentials and arbitrary hosts never reach gh or the evidence document.
func githubRepository(remote string) (string, bool) {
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
	parts := strings.Split(path, "/")
	if len(parts) != 2 || !repositoryPart.MatchString(parts[0]) || !repositoryPart.MatchString(parts[1]) || parts[0] == "." || parts[0] == ".." || parts[1] == "." || parts[1] == ".." {
		return "", false
	}
	return path, true
}

type pullRequestProof struct {
	Number   int    `json:"number"`
	State    string `json:"state"`
	MergedAt string `json:"merged_at"`
	MergeSHA string `json:"merge_commit_sha"`
	HeadSHA  string `json:"head_sha"`
}

func githubPullRequests(ctx context.Context, repo, head string) ([]pullRequestProof, error) {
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
		return nil, githubMetadataReadError(stderr, err)
	}
	var proofs []pullRequestProof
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

// Only a finite status and a fixed unknown-commit classification may escape a
// failed read. CLI text, response bodies, headers and credentials remain private.
// A repository-unknown commit is still missing evidence, never an empty PR list.
func githubMetadataReadError(stderr []byte, runErr error) error {
	generic := errors.New("GitHub metadata read failed")
	var exit *exec.ExitError
	if !errors.As(runErr, &exit) || exit.ExitCode() == 0 {
		return generic
	}
	var status string
	unknownCommit := false
	for _, line := range strings.Split(string(stderr), "\n") {
		line = strings.TrimRight(line, "\r\t ")
		if len(line) > 1024 {
			continue
		}
		fields := githubCLIHTTPError.FindStringSubmatch(line)
		if len(fields) != 3 {
			continue
		}
		if status != "" && status != fields[2] {
			return generic
		}
		status = fields[2]
		unknownCommit = unknownCommit || (status == "422" && strings.HasPrefix(fields[1], "No commit found for SHA: "))
	}
	if status == "" {
		return generic
	}
	if unknownCommit {
		return errors.New("GitHub metadata read failed: HTTP 422; commit unknown to prescribed repository")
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
