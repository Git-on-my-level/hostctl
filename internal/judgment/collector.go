package judgment

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"

	"hostctl/internal/boundedexec"
	"hostctl/internal/vcs/githubproof"
	"hostctl/internal/vcs/gittool"
)

// Collector owns only one explicit judge invocation's remote observations.
// Nothing survives a run or renews a remote fact without another live read.
// Local state is always snapshotted independently for each candidate path.
// Its methods are safe for concurrent use: mu guards only the per-repository
// maps, so snapshot, fetch, and completion probes overlap. The judge collects
// evidence for a rotating window in parallel, and admission previews share
// one collector.
type Collector struct {
	mu                sync.Mutex
	fetched           map[string]error
	fetching          map[string]*fetchCall
	defaults          map[string]gitObservation
	pulls             map[string]pullObservation
	observations      map[string]remoteObservation
	refAdvertisements map[string]gitObservation
	pullRefs          map[string]referenceObservation
	requests          *githubproof.RequestCache
	// fetchContext, when set, is the whole pass's context. A fetch is shared
	// by every candidate of one repository, so it must not inherit the first
	// candidate's short budget: killed mid-transfer, it leaves its pack behind
	// and the next run downloads the same objects again.
	fetchContext context.Context
}

// fetchCall coordinates one in-flight git fetch so concurrent CollectRemote
// callers share a single subprocess instead of racing the object-store lock.
type fetchCall struct {
	done chan struct{}
	err  error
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
	return &Collector{fetched: map[string]error{}, fetching: map[string]*fetchCall{}, defaults: map[string]gitObservation{}, pulls: map[string]pullObservation{}, observations: map[string]remoteObservation{}, refAdvertisements: map[string]gitObservation{}, pullRefs: map[string]referenceObservation{}, requests: githubproof.NewRequestCache()}
}

// bind shares this pass's open-request metadata cache. Child candidate
// contexts do not; attaching it here keeps one read per repository.
func (c *Collector) bind(ctx context.Context) context.Context {
	if c == nil {
		return ctx
	}
	return githubproof.WithRequestCache(ctx, c.requests)
}

// WithFetchContext runs this collector's shared fetches under ctx, the pass's
// own deadline, rather than under whichever candidate asked first. Callers
// still stop waiting at their own deadline.
func (c *Collector) WithFetchContext(ctx context.Context) *Collector {
	c.mu.Lock()
	c.fetchContext = ctx
	c.mu.Unlock()
	return c
}

func (c *Collector) Collect(ctx context.Context, path string) Evidence {
	return c.CollectRemote(ctx, path, "origin")
}

func (c *Collector) CollectRemote(ctx context.Context, path, remote string) Evidence {
	return collect(c.bind(ctx), path, remote, nil, c)
}

func (c *Collector) fetchOnce(ctx context.Context, path, remote, repositoryKey string) error {
	c.mu.Lock()
	if err, ok := c.fetched[repositoryKey]; ok {
		c.mu.Unlock()
		return err
	}
	if call, ok := c.fetching[repositoryKey]; ok {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	call := &fetchCall{done: make(chan struct{})}
	c.fetching[repositoryKey] = call
	fetchCtx := c.fetchContext
	c.mu.Unlock()
	if fetchCtx == nil {
		fetchCtx = ctx
	}
	go func() {
		err := fetchRemote(fetchCtx, path, remote)
		c.mu.Lock()
		c.fetched[repositoryKey] = err
		call.err = err
		delete(c.fetching, repositoryKey)
		close(call.done)
		c.mu.Unlock()
	}()
	select {
	case <-call.done:
		return call.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Collector) rememberedObservation(key string) (remoteObservation, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	observed, ok := c.observations[key]
	if !ok {
		return remoteObservation{}, false
	}
	return remoteObservation{append([]string{}, observed.evidence...), observed.completion, observed.reason, observed.problem}, true
}

func (c *Collector) rememberObservation(key string, observed remoteObservation) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.observations[key] = observed
}

// Completion is the completed-work verdict for one head, from live
// prescribed-remote evidence alone: no fetch, no document write, no local
// mutation. It is the admission-safe counterpart of judge evidence
// collection, and it never consults cached prior answers — only this
// collector's in-run dedup of remote reads. opts selects which proofs may
// run; the zero value runs containment only.
func (c *Collector) Completion(ctx context.Context, path, remote, head string, opts CompletionOptions) Completion {
	ctx = c.bind(ctx)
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
	// PatchEquivalence allows exact whole-tree equality against the live
	// prescribed default branch tip. The legacy config name is retained.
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
		if len(args) == 6 && args[0] == "ls-remote" && args[1] == "--symref" && args[4] == "refs/heads/*" && args[5] == "HEAD" {
			key := repository + ":" + args[3]
			return c.gitObservation(c.defaults, key, func() (string, error) {
				return readGit(ctx, path, args...)
			})
		}
		if len(args) == 4 && args[0] == "ls-remote" && args[1] == "--quiet" && remoteName.MatchString(args[2]) && exactRef(args[3]) {
			key := repository + ":" + args[2] + ":" + args[3]
			return c.gitObservation(c.refAdvertisements, key, func() (string, error) {
				if pullRefName.MatchString(args[3]) {
					return c.pullRefAdvertisement(ctx, path, repository, args[2], args[3], readPullRefs)
				}
				return readGit(ctx, path, args...)
			})
		}
		return readGit(ctx, path, args...)
	}
}

func (c *Collector) gitObservation(cache map[string]gitObservation, key string, load func() (string, error)) (string, error) {
	c.mu.Lock()
	if r, ok := cache[key]; ok {
		c.mu.Unlock()
		return r.text, r.err
	}
	c.mu.Unlock()
	text, err := load()
	c.mu.Lock()
	if r, ok := cache[key]; ok {
		c.mu.Unlock()
		return r.text, r.err
	}
	cache[key] = gitObservation{text, err}
	c.mu.Unlock()
	return text, err
}

func (c *Collector) pullRefAdvertisement(ctx context.Context, path, repository, remote, ref string, readPullRefs func(context.Context, string, string) (string, error)) (string, error) {
	remoteKey := repository + ":" + remote
	c.mu.Lock()
	refs, ok := c.pullRefs[remoteKey]
	c.mu.Unlock()
	if !ok {
		listing, err := readPullRefs(ctx, path, remote)
		if err == nil {
			refs.refs, err = parsePullRefAdvertisements(listing)
		}
		if err != nil {
			err = errors.New("pull request reference advertisement unavailable or exceeded its bounds")
		}
		refs.err = err
		c.mu.Lock()
		if existing, exists := c.pullRefs[remoteKey]; exists {
			refs = existing
		} else {
			c.pullRefs[remoteKey] = refs
		}
		c.mu.Unlock()
	}
	if refs.err != nil {
		return "", refs.err
	}
	if head, ok := refs.refs[ref]; ok {
		return head + "\t" + ref, nil
	}
	return "", nil
}

const maxPullRefAdvertisements = 40000

var pullRefName = regexp.MustCompile(`^refs/pull/[1-9][0-9]*/head$`)

func exactRef(ref string) bool {
	return strings.HasPrefix(ref, "refs/") && !strings.ContainsAny(ref, "*?[\x00\r\n\t ")
}

func readPullRefAdvertisements(ctx context.Context, path, remote string) (string, error) {
	// This reader is reachable only from explicit writable judge collection.
	// One complete advertisement replaces serial handshakes for each PR head.
	args := gittool.ReadArgs("-C", path, "ls-remote", "--quiet", remote, "refs/pull/*/head")
	out, _, err := boundedexec.RunSeparate(ctx, "", gittool.ReadEnv(), 30*time.Second, boundedexec.MaxOutput, gittool.Path, args...)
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
	c.mu.Lock()
	if r, ok := c.pulls[key]; ok {
		rows := append([]pullRequestProof{}, r.rows...)
		err := r.err
		c.mu.Unlock()
		return rows, err
	}
	c.mu.Unlock()
	rows, err := githubPullRequests(ctx, repo, head)
	c.mu.Lock()
	if r, ok := c.pulls[key]; ok {
		cached := append([]pullRequestProof{}, r.rows...)
		cachedErr := r.err
		c.mu.Unlock()
		return cached, cachedErr
	}
	c.pulls[key] = pullObservation{append([]pullRequestProof{}, rows...), err}
	c.mu.Unlock()
	return rows, err
}
