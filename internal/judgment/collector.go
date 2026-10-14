package judgment

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"hostctl/internal/boundedexec"
	"hostctl/internal/vcs/gittool"
)

// Collector owns only one explicit judge invocation's remote observations.
// Nothing survives a run or renews a remote fact without another live read.
// Local state is always snapshotted independently for each candidate path.
// Its methods are safe for concurrent use: the judge collects evidence for a
// rotating window in parallel, and admission previews share one collector.
type Collector struct {
	mu                sync.Mutex
	fetched           map[string]error
	defaults          map[string]gitObservation
	pulls             map[string]pullObservation
	observations      map[string]remoteObservation
	refAdvertisements map[string]gitObservation
	pullRefs          map[string]referenceObservation
}

type gitObservation struct {
	text string
	err  error
}
type pullObservation struct {
	rows []pullRequestProof
	err  error
}
type referenceObservation struct {
	refs map[string]string
	err  error
}
type remoteObservation struct {
	evidence                    []string
	completion, reason, problem string
}

func NewCollector() *Collector {
	return &Collector{fetched: map[string]error{}, defaults: map[string]gitObservation{}, pulls: map[string]pullObservation{}, observations: map[string]remoteObservation{}, refAdvertisements: map[string]gitObservation{}, pullRefs: map[string]referenceObservation{}}
}

func (c *Collector) Collect(ctx context.Context, path string) Evidence {
	return c.CollectRemote(ctx, path, "origin")
}

func (c *Collector) CollectRemote(ctx context.Context, path, remote string) Evidence {
	c.mu.Lock()
	defer c.mu.Unlock()
	return collect(ctx, path, remote, c.fetched, c)
}

// Completion is the completed-work verdict for one head, from live
// prescribed-remote evidence alone: no fetch, no document write, no local
// mutation. It is the admission-safe counterpart of judge evidence
// collection, and it never consults cached prior answers — only this
// collector's in-run dedup of remote reads. opts selects which proofs may
// run; the zero value runs containment only.
func (c *Collector) Completion(ctx context.Context, path, remote, head string, opts CompletionOptions) Completion {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := Evidence{Path: path, Head: head, RemoteEvidence: []string{}}
	if !remoteName.MatchString(remote) {
		return Completion{State: "unresolved", Reason: "prescribed remote name is unsupported", Problem: "prescribed remote name is unsupported"}
	}
	identity, err := git(ctx, path, "remote", "get-url", remote)
	if err != nil {
		return Completion{State: "unresolved", Reason: remote + " identity unavailable", Problem: remote + " identity unavailable"}
	}
	repositoryKey := "admission:" + remote + ":" + Digest([]byte(identity))
	collectCompletionOpts(ctx, path, remote, &e, c.gitReader(repositoryKey), c.pullReader, opts)
	return Completion{State: e.Completion, Reason: e.CompletionReason, Citations: e.RemoteEvidence, Problem: e.Problem}
}

// Completion is the completed-work answer for one head. State is concluded,
// open, or unresolved; Problem non-empty means the evidence is incomplete and
// the verdict must not be read as "looked and found nothing".
type Completion struct {
	State     string
	Reason    string
	Citations []string
	Problem   string
}

// CompletionOptions selects which concluded-work proofs may run.
type CompletionOptions struct {
	// PatchEquivalence allows the git cherry patch-id proof against the live
	// prescribed default branch tip.
	PatchEquivalence bool
	// GitHubPulls allows the merged-pull-request proof for GitHub remotes.
	GitHubPulls bool
}

func observationOf(e Evidence) remoteObservation {
	return remoteObservation{append([]string{}, e.RemoteEvidence...), e.Completion, e.CompletionReason, e.Problem}
}
func (r remoteObservation) apply(e *Evidence) {
	e.RemoteEvidence = append([]string{}, r.evidence...)
	e.Completion, e.CompletionReason, e.Problem = r.completion, r.reason, r.problem
}

func (c *Collector) gitReader(repository string) func(context.Context, string, ...string) (string, error) {
	return c.gitReaderWith(repository, git, readPullRefAdvertisements)
}

func (c *Collector) gitReaderWith(repository string, readGit func(context.Context, string, ...string) (string, error), readPullRefs func(context.Context, string, string) (string, error)) func(context.Context, string, ...string) (string, error) {
	return func(ctx context.Context, path string, args ...string) (string, error) {
		if len(args) == 5 && args[0] == "ls-remote" && args[1] == "--symref" && args[4] == "HEAD" {
			key := repository + ":" + args[3]
			if r, ok := c.defaults[key]; ok {
				return r.text, r.err
			}
			text, err := readGit(ctx, path, args...)
			c.defaults[key] = gitObservation{text, err}
			return text, err
		}
		if len(args) == 4 && args[0] == "ls-remote" && args[1] == "--quiet" && remoteName.MatchString(args[2]) && exactRef(args[3]) {
			key := repository + ":" + args[2] + ":" + args[3]
			if r, ok := c.refAdvertisements[key]; ok {
				return r.text, r.err
			}
			var text string
			var err error
			if pullRefName.MatchString(args[3]) {
				remoteKey := repository + ":" + args[2]
				refs, ok := c.pullRefs[remoteKey]
				if !ok {
					var listing string
					listing, err = readPullRefs(ctx, path, args[2])
					if err == nil {
						refs.refs, err = parsePullRefAdvertisements(listing)
					}
					if err != nil {
						err = errors.New("pull request reference advertisement unavailable or exceeded its bounds")
					}
					refs.err = err
					c.pullRefs[remoteKey] = refs
				}
				err = refs.err
				if head, ok := refs.refs[args[3]]; ok && err == nil {
					text = head + "\t" + args[3]
				}
			} else {
				text, err = readGit(ctx, path, args...)
			}
			c.refAdvertisements[key] = gitObservation{text, err}
			return text, err
		}
		return readGit(ctx, path, args...)
	}
}

const maxPullRefAdvertisements = 40000

var pullRefName = regexp.MustCompile(`^refs/pull/[1-9][0-9]*/head$`)

func exactRef(ref string) bool {
	return strings.HasPrefix(ref, "refs/") && !strings.ContainsAny(ref, "*?[\x00\r\n\t ")
}

func readPullRefAdvertisements(ctx context.Context, path, remote string) (string, error) {
	// This reader is reachable only from explicit writable judge collection.
	// One complete advertisement replaces serial handshakes for each PR head.
	args := []string{"--no-replace-objects", "-c", "advice.graftFileDeprecated=false", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-C", path, "ls-remote", "--quiet", remote, "refs/pull/*/head"}
	out, _, err := boundedexec.RunSeparate(ctx, "", append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GIT_GRAFT_FILE=/dev/null"), 30*time.Second, boundedexec.MaxOutput, gittool.Path, args...)
	return string(out), err
}

func parsePullRefAdvertisements(listing string) (map[string]string, error) {
	if len(listing) > boundedexec.MaxOutput {
		return nil, errors.New("reference advertisement byte limit exceeded")
	}
	refs := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(listing), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 || !objectID(fields[0]) || !pullRefName.MatchString(fields[1]) {
			return nil, errors.New("reference advertisement is malformed")
		}
		if _, duplicate := refs[fields[1]]; duplicate {
			return nil, errors.New("reference advertisement contains duplicate refs")
		}
		refs[fields[1]] = fields[0]
		if len(refs) > maxPullRefAdvertisements {
			return nil, errors.New("reference advertisement count limit exceeded")
		}
	}
	return refs, nil
}

func (c *Collector) pullReader(ctx context.Context, repo, head string) ([]pullRequestProof, error) {
	key := repo + ":" + head
	if r, ok := c.pulls[key]; ok {
		return append([]pullRequestProof{}, r.rows...), r.err
	}
	rows, err := githubPullRequests(ctx, repo, head)
	c.pulls[key] = pullObservation{append([]pullRequestProof{}, rows...), err}
	return rows, err
}
