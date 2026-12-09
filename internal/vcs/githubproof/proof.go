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
	"strconv"
	"strings"
	"sync"
	"time"

	"hostctl/internal/boundedexec"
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
	parts := strings.Split(path, "/")
	if len(parts) != 2 || !repositoryPart.MatchString(parts[0]) || !repositoryPart.MatchString(parts[1]) || parts[0] == "." || parts[0] == ".." || parts[1] == "." || parts[1] == ".." {
		return "", false
	}
	return path, true
}

type PullRequest struct {
	Number   int    `json:"number"`
	State    string `json:"state"`
	MergedAt string `json:"merged_at"`
	MergeSHA string `json:"merge_commit_sha"`
	HeadSHA  string `json:"head_sha"`
}

func PullRequests(ctx context.Context, repo, head string) ([]PullRequest, error) {
	if !knownRepository(repo) || !objectID(head) {
		return nil, errors.New("GitHub metadata response invalid")
	}
	endpoint := "repos/" + repo + "/commits/" + head + "/pulls?per_page=100"
	stdout, err := ghMetadata(ctx, endpoint, "map({number,state,merged_at,merge_commit_sha,head_sha:.head.sha})", head)
	if err != nil {
		return nil, err
	}
	return decodePullRequests(stdout, false)
}

// OpenPullRequests lists open pull requests of repo, including requests whose
// heads live on a fork. A full page is incomplete coverage, never an empty set.
func OpenPullRequests(ctx context.Context, repo string) ([]PullRequest, error) {
	if !knownRepository(repo) {
		return nil, errors.New("GitHub metadata response invalid")
	}
	load := func() ([]PullRequest, error) {
		endpoint := "repos/" + repo + "/pulls?state=open&per_page=100"
		stdout, err := ghMetadata(ctx, endpoint, "map({number,state,head_sha:.head.sha})", "")
		if err != nil {
			return nil, err
		}
		return decodePullRequests(stdout, true)
	}
	if cache := requestCacheFrom(ctx); cache != nil {
		return cache.open(ctx, repo, load)
	}
	return load()
}

// ExamineOpenRequests reports whether an open pull request of repo, including
// one whose head lives on a fork, equals or contains sha. openNumber is
// non-zero when one does. absent is true only when every open request was
// examined and none does. A non-nil error means the examination did not
// finish: callers must keep the commits lookup's unknown-commit answer a
// failed read, not proof that no request exists.
//
// isAncestor reports whether sha is an ancestor of headSHA from local objects.
// A false nil result means that head is present and does not contain sha. Any
// error means the relationship was not decided, and that request's commit list
// is read instead. The commits-to-pulls lookup can answer that the base
// repository does not hold sha while an open fork head still equals or
// contains it, including just after a fork push, and that answer is not stable.
func ExamineOpenRequests(ctx context.Context, repo, sha string, isAncestor func(headSHA string) (bool, error)) (openNumber int, absent bool, err error) {
	if isAncestor == nil || !knownRepository(repo) || !objectID(sha) {
		return 0, false, errors.New("GitHub metadata response invalid")
	}
	open, err := OpenPullRequests(ctx, repo)
	if err != nil {
		return 0, false, err
	}
	for _, p := range open {
		if p.HeadSHA == sha {
			return p.Number, false, nil
		}
		contained, ancErr := isAncestor(p.HeadSHA)
		if ancErr != nil {
			yes, containsErr := pullRequestContains(ctx, repo, p.Number, sha)
			if containsErr != nil {
				return 0, false, containsErr
			}
			if yes {
				return p.Number, false, nil
			}
			continue
		}
		if contained {
			return p.Number, false, nil
		}
	}
	return 0, true, nil
}

func pullRequestContains(ctx context.Context, repo string, number int, sha string) (bool, error) {
	load := func() (map[string]struct{}, error) {
		return loadPullRequestCommits(ctx, repo, number)
	}
	if cache := requestCacheFrom(ctx); cache != nil {
		return cache.contains(ctx, repo, number, sha, load)
	}
	shas, err := load()
	if err != nil {
		return false, err
	}
	_, ok := shas[sha]
	return ok, nil
}

func loadPullRequestCommits(ctx context.Context, repo string, number int) (map[string]struct{}, error) {
	if !knownRepository(repo) || number <= 0 {
		return nil, errors.New("GitHub metadata response invalid")
	}
	shas := map[string]struct{}{}
	for page := 1; page <= 3; page++ {
		endpoint := "repos/" + repo + "/pulls/" + strconv.Itoa(number) + "/commits?per_page=100&page=" + strconv.Itoa(page)
		stdout, err := ghMetadata(ctx, endpoint, "map(.sha)", "")
		if err != nil {
			return nil, err
		}
		var rows []string
		if err := json.Unmarshal(stdout, &rows); err != nil || rows == nil {
			return nil, errors.New("GitHub metadata response invalid")
		}
		if len(rows) > 100 {
			return nil, errors.New("GitHub metadata page limit reached; completion coverage is incomplete")
		}
		for _, row := range rows {
			if !objectID(row) {
				return nil, errors.New("GitHub metadata row invalid")
			}
			shas[row] = struct{}{}
		}
		if len(rows) < 100 {
			// GitHub caps this list at 250 commits. A short page at that cap
			// is truncated coverage, not proof the commit is absent.
			if len(shas) >= 250 {
				return nil, errors.New("GitHub metadata page limit reached; completion coverage is incomplete")
			}
			return shas, nil
		}
	}
	return nil, errors.New("GitHub metadata page limit reached; completion coverage is incomplete")
}

func ghMetadata(ctx context.Context, endpoint, jq, head string) ([]byte, error) {
	gh, err := ghPath()
	if err != nil {
		return nil, errors.New("GitHub reader gh is unavailable")
	}
	// Only metadata enters the bounded output; descriptions, file contents,
	// credentials and mutable title text never enter model evidence.
	// gh writes the HTTP status on stderr and a JSON body on stdout. That body
	// has no trailing newline, so a combined buffer glues the status line onto
	// it and the anchored classifier cannot see it. Both streams share the
	// 256 KiB budget.
	stdout, stderr, err := boundedexec.RunSeparate(ctx, "", append(os.Environ(), "GH_PROMPT_DISABLED=1"), 30*time.Second, 256<<10, gh, "api", "--hostname", "github.com", endpoint, "--jq", jq)
	if err != nil {
		return nil, MetadataReadError(stderr, err, head)
	}
	return stdout, nil
}

func decodePullRequests(stdout []byte, openOnly bool) ([]PullRequest, error) {
	var proofs []PullRequest
	if err := json.Unmarshal(stdout, &proofs); err != nil || proofs == nil {
		return nil, errors.New("GitHub metadata response invalid")
	}
	if len(proofs) >= 100 {
		return nil, errors.New("GitHub metadata page limit reached; completion coverage is incomplete")
	}
	for _, p := range proofs {
		if p.Number <= 0 || !objectID(p.HeadSHA) {
			return nil, errors.New("GitHub metadata row invalid")
		}
		if openOnly {
			if p.State != "open" {
				return nil, errors.New("GitHub metadata row invalid")
			}
			continue
		}
		if p.State != "open" && p.State != "closed" {
			return nil, errors.New("GitHub metadata row invalid")
		}
	}
	return proofs, nil
}

func knownRepository(name string) bool {
	parts := strings.Split(name, "/")
	if len(parts) != 2 || parts[0] == "." || parts[0] == ".." || parts[1] == "." || parts[1] == ".." {
		return false
	}
	return repositoryPart.MatchString(parts[0]) && repositoryPart.MatchString(parts[1])
}

// RequestCache deduplicates open-request metadata within one judge or apply
// pass. A later pass must read again; the cache does not outlive the collector
// or delivery that created it.
type RequestCache struct {
	mu      sync.Mutex
	lists   map[string]cachedOpen
	commits map[string]cachedCommits
}

type cachedOpen struct {
	rows []PullRequest
	err  error
}

type cachedCommits struct {
	shas map[string]struct{}
	err  error
}

func NewRequestCache() *RequestCache {
	return &RequestCache{lists: map[string]cachedOpen{}, commits: map[string]cachedCommits{}}
}

type requestCacheKey struct{}

// WithRequestCache attaches cache to ctx. A nil cache leaves ctx unchanged.
func WithRequestCache(ctx context.Context, cache *RequestCache) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if cache == nil {
		return ctx
	}
	return context.WithValue(ctx, requestCacheKey{}, cache)
}

func requestCacheFrom(ctx context.Context) *RequestCache {
	if ctx == nil {
		return nil
	}
	cache, _ := ctx.Value(requestCacheKey{}).(*RequestCache)
	return cache
}

func (c *RequestCache) open(ctx context.Context, repo string, load func() ([]PullRequest, error)) ([]PullRequest, error) {
	c.mu.Lock()
	if e, ok := c.lists[repo]; ok {
		c.mu.Unlock()
		return append([]PullRequest{}, e.rows...), e.err
	}
	c.mu.Unlock()
	rows, err := load()
	if ctx.Err() != nil {
		if err == nil {
			err = ctx.Err()
		}
		return nil, err
	}
	c.mu.Lock()
	if e, ok := c.lists[repo]; ok {
		c.mu.Unlock()
		return append([]PullRequest{}, e.rows...), e.err
	}
	c.lists[repo] = cachedOpen{append([]PullRequest{}, rows...), err}
	c.mu.Unlock()
	return rows, err
}

func (c *RequestCache) contains(ctx context.Context, repo string, number int, sha string, load func() (map[string]struct{}, error)) (bool, error) {
	key := repo + "#" + strconv.Itoa(number)
	c.mu.Lock()
	if e, ok := c.commits[key]; ok {
		c.mu.Unlock()
		if e.err != nil {
			return false, e.err
		}
		_, found := e.shas[sha]
		return found, nil
	}
	c.mu.Unlock()
	shas, err := load()
	if ctx.Err() != nil {
		if err == nil {
			err = ctx.Err()
		}
		return false, err
	}
	c.mu.Lock()
	if e, ok := c.commits[key]; ok {
		c.mu.Unlock()
		if e.err != nil {
			return false, e.err
		}
		_, found := e.shas[sha]
		return found, nil
	}
	stored := shas
	if stored == nil {
		stored = map[string]struct{}{}
	}
	c.commits[key] = cachedCommits{stored, err}
	c.mu.Unlock()
	if err != nil {
		return false, err
	}
	_, found := shas[sha]
	return found, nil
}

var githubCLIHTTPError = regexp.MustCompile(`^gh: (.+) \(HTTP ([45][0-9]{2})\)$`)

// ErrUnknownCommit is GitHub's answer that the commits-to-pulls lookup did not
// find the requested object in the prescribed repository. It is not proof that
// no pull request preserves or contains that object: a fork head can be absent
// from the base repository, including just after a fork push, and the same
// answer is not stable. Callers must examine open requests, fork heads
// included, before treating it as unresolved completion or as non-delivery.
// If that examination fails or cannot decide containment, this sentinel stays
// a failed read. Every other failed read, including any other HTTP 422, is
// missing evidence and is never this sentinel.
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
