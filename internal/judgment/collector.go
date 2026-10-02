package judgment

import "context"

// Collector owns only one explicit judge invocation's remote observations.
// Nothing survives a run or renews a remote fact without another live read.
// Local state is always snapshotted independently for each candidate path.
type Collector struct {
	fetched      map[string]error
	defaults     map[string]gitObservation
	pulls        map[string]pullObservation
	observations map[string]remoteObservation
}

type gitObservation struct {
	text string
	err  error
}
type pullObservation struct {
	rows []pullRequestProof
	err  error
}
type remoteObservation struct {
	evidence                    []string
	completion, reason, problem string
}

func NewCollector() *Collector {
	return &Collector{fetched: map[string]error{}, defaults: map[string]gitObservation{}, pulls: map[string]pullObservation{}, observations: map[string]remoteObservation{}}
}

func (c *Collector) Collect(ctx context.Context, path string) Evidence {
	return c.CollectRemote(ctx, path, "origin")
}

func (c *Collector) CollectRemote(ctx context.Context, path, remote string) Evidence {
	return collect(ctx, path, remote, c.fetched, c)
}

func observationOf(e Evidence) remoteObservation {
	return remoteObservation{append([]string{}, e.RemoteEvidence...), e.Completion, e.CompletionReason, e.Problem}
}
func (r remoteObservation) apply(e *Evidence) {
	e.RemoteEvidence = append([]string{}, r.evidence...)
	e.Completion, e.CompletionReason, e.Problem = r.completion, r.reason, r.problem
}

func (c *Collector) gitReader(repository string) func(context.Context, string, ...string) (string, error) {
	return func(ctx context.Context, path string, args ...string) (string, error) {
		if len(args) == 5 && args[0] == "ls-remote" && args[1] == "--symref" && args[4] == "HEAD" {
			if r, ok := c.defaults[repository]; ok {
				return r.text, r.err
			}
			text, err := git(ctx, path, args...)
			c.defaults[repository] = gitObservation{text, err}
			return text, err
		}
		return git(ctx, path, args...)
	}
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
