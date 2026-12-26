package recovery

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ReviewOptions is one class's prescribed review, plus this run's inputs.
type ReviewOptions struct {
	Authority        Authority
	AuthorityID      string
	Workspace        string
	SubjectRef       string
	RegenerableNames []string
	MaxItems         int
	MaxAge           time.Duration
	Now              time.Time
	// Protection reports a keep marker on a recovery or its ancestry.
	Protection func(context.Context, string) (string, error)
	// Bind and Measure are seams; production uses the package functions.
	Bind    func(context.Context, string) (Live, error)
	Measure func(context.Context, Recovery, []string) (Measured, error)
}

// ReviewStats says what one review pass did and did not do.
type ReviewStats struct {
	Recoveries int `json:"recoveries"`
	Malformed  int `json:"malformed_bundles"`
	// Protected counts recoveries left alone because they or an enclosing
	// directory carry a keep marker: looked, and found a pin.
	Protected int `json:"protected"`
	// ProtectionErrors counts recoveries whose keep-marker probe failed:
	// nobody looked, so they are neither asked about nor called protected.
	ProtectionErrors int `json:"protection_errors"`
	Unbound          int `json:"unbound"`
	Asked            int `json:"asked"`
	Answered         int `json:"answered"`
	Pending          int `json:"pending"`
	Unclear          int `json:"unclear"`
	Closed           int `json:"closed"`
	Deferred         int `json:"deferred"`
	// AwaitingStrip counts recoveries not yet asked about because their
	// regenerable artifacts are still present: stripping them changes the
	// tree, which would void any answer given first.
	AwaitingStrip int `json:"awaiting_strip"`
	ReadErrors    int `json:"read_errors"`
	FileErrors    int `json:"file_errors"`
}

// Limited reports a pass that left reviewable work for a later run.
func (s ReviewStats) Limited() bool {
	return s.Deferred > 0 || s.Unbound > 0 || s.ProtectionErrors > 0 || s.ReadErrors > 0 || s.FileErrors > 0
}

// Review reconciles previous with the recoveries on disk: it carries requests
// whose recovery is unchanged and that were recorded by the prescribed
// authority, reads answers for open requests, and files new requests for
// recoveries nobody has been asked about at their current state.
// It never decides anything itself.
func Review(ctx context.Context, previous Document, recoveries []Recovery, malformed int, opts ReviewOptions) (Document, ReviewStats) {
	bind := opts.Bind
	if bind == nil {
		bind = Bind
	}
	measure := opts.Measure
	if measure == nil {
		measure = MeasureItem
	}
	stats := ReviewStats{Recoveries: len(recoveries), Malformed: malformed}
	// An answer recorded by another authority is not this prescription's
	// answer. Carrying it would keep a decision across assurance models
	// after the document is rewritten under the new authority.
	prior := map[string]Item{}
	if previous.RecordedBy(opts.AuthorityID) {
		for _, item := range previous.Items {
			prior[item.Recovery] = item
		}
	}
	next := Document{Schema: DocumentSchema, GeneratedAt: opts.Now.UTC().Format(time.RFC3339Nano), AuthorityID: opts.AuthorityID, Workspace: opts.Workspace, Items: []Item{}}
	asked := 0
	for _, rec := range recoveries {
		if opts.Protection != nil {
			marker, err := opts.Protection(ctx, rec.Path)
			if err != nil || marker != "" {
				if err != nil {
					stats.ProtectionErrors++
				} else {
					stats.Protected++
				}
				if item, ok := prior[rec.Path]; ok {
					next.Items = append(next.Items, item)
				}
				continue
			}
		}
		live, err := bind(ctx, rec.Path)
		if err != nil {
			stats.Unbound++
			continue
		}
		item, carried := prior[rec.Path]
		if !carried || item.Device != live.Device || item.Inode != live.Inode || item.StateDigest != live.StateDigest {
			// The tree changed since anyone looked: an earlier answer is about
			// a different tree, so it is discarded rather than inherited.
			item = Item{Recovery: rec.Path, Device: live.Device, Inode: live.Inode, StateDigest: live.StateDigest, Head: rec.Manifest.Head, Branch: rec.Manifest.Branch, UniqueCommits: len(rec.Manifest.UniqueCommits)}
		}
		if item.Outcome == OutcomePending {
			answer, err := opts.Authority.Read(ctx, item.AskID)
			switch {
			case err != nil:
				stats.ReadErrors++
			case answer.Outcome == OutcomeAnswered:
				if decision := DecisionFor(answer.Text); decision != "" {
					item.Outcome, item.Decision, item.DecidedBy, item.DecidedAt = OutcomeAnswered, decision, answer.Responder, answer.At
				} else {
					item.Outcome = OutcomeUnclear
				}
			case answer.Outcome == OutcomeClosed:
				item.Outcome = OutcomeClosed
			}
		}
		if needsAsk(item, opts.Now, opts.MaxAge) {
			if asked >= opts.MaxItems {
				stats.Deferred++
				next.Items = append(next.Items, unasked(item))
				continue
			}
			measured, err := measure(ctx, rec, opts.RegenerableNames)
			if err != nil {
				stats.FileErrors++
				next.Items = append(next.Items, unasked(item))
				continue
			}
			item = unasked(item)
			item.Head, item.Branch, item.UniqueCommits = measured.Head, measured.Branch, measured.UniqueCommits
			item.CodeBytes, item.RegenerableBytes = measured.CodeBytes, measured.RegenerableBytes
			if item.RegenerableBytes > 0 {
				stats.AwaitingStrip++
				next.Items = append(next.Items, item)
				continue
			}
			askID, askedBy, err := opts.Authority.File(ctx, askFor(item, measured.otherIgnored, opts.SubjectRef))
			if err != nil {
				stats.FileErrors++
				next.Items = append(next.Items, item)
				continue
			}
			asked++
			stats.Asked++
			item.AskID, item.AskedBy, item.AskedAt, item.Outcome = askID, askedBy, opts.Now.UTC().Format(time.RFC3339Nano), OutcomePending
		}
		switch item.Outcome {
		case OutcomeAnswered:
			stats.Answered++
		case OutcomePending:
			stats.Pending++
		case OutcomeUnclear:
			stats.Unclear++
		case OutcomeClosed:
			stats.Closed++
		}
		next.Items = append(next.Items, item)
	}
	return next, stats
}

// needsAsk is true for a recovery nobody was asked about at this state, and
// for a removal decision that expired before anything acted on it. A keep, an
// unclear answer or a closed request stands until the tree changes.
func needsAsk(item Item, now time.Time, maxAge time.Duration) bool {
	if item.AskID == "" {
		return true
	}
	if item.Outcome == OutcomeAnswered && item.Decision != DecisionKeep {
		decided, err := parseUTC(item.DecidedAt)
		return err != nil || now.Sub(decided) > maxAge
	}
	return false
}

func unasked(item Item) Item {
	item.AskID, item.AskedBy, item.AskedAt, item.Outcome = "", "", "", ""
	item.Decision, item.DecidedBy, item.DecidedAt = "", "", ""
	return item
}

// Measured is the evidence a decider sees about one recovery.
type Measured struct {
	Item
	otherIgnored []string
}

// MeasureItem fills the evidence a decider sees, including the ignored
// content outside regenerable artifacts: the only thing a reclaim loses.
func MeasureItem(ctx context.Context, rec Recovery, names []string) (Measured, error) {
	regenerable, err := Regenerable(ctx, rec.Path, names)
	if err != nil {
		return Measured{}, err
	}
	code, artifacts, err := Measure(ctx, rec.Path, regenerable)
	if err != nil {
		return Measured{}, err
	}
	other, err := OtherIgnored(ctx, rec.Path, regenerable)
	if err != nil {
		return Measured{}, err
	}
	return Measured{Item: Item{Head: rec.Manifest.Head, Branch: rec.Manifest.Branch, UniqueCommits: len(rec.Manifest.UniqueCommits), CodeBytes: code, RegenerableBytes: artifacts}, otherIgnored: other}, nil
}

func askFor(item Item, otherIgnored []string, subject string) Ask {
	// Commits stay on their branch and untracked files in the bundle, so a
	// reclaim loses only ignored content that is not a regenerable artifact.
	recommend := AnswerReclaim
	if len(otherIgnored) > 0 {
		recommend = AnswerKeep
	}
	branch := item.Branch
	if branch == "" {
		branch = "detached at " + shortID(item.Head)
	}
	title := fmt.Sprintf("Retained worktree %s: reclaim or keep?", branch)
	if runes := []rune(title); len(runes) > 100 {
		title = string(runes[:97]) + "..."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## Decision\n\nWhat should happen to the retained worktree for `%s`?\n\n", branch)
	fmt.Fprintf(&b, "## Context\n\nhostctl moved this worktree into salvage because it held work no remote contained. It is kept whole until someone decides.\n\n")
	fmt.Fprintf(&b, "- Path: `%s`\n- HEAD: `%s` (kept reachable after a reclaim: on its branch, or pinned under refs/hostctl/recovered/)\n- Unique commits recorded at salvage: %d\n- Size: %s (regenerable artifacts were already removed)\n\n", item.Recovery, item.Head, item.UniqueCommits, humanBytes(item.CodeBytes))
	if len(otherIgnored) == 0 {
		fmt.Fprintf(&b, "No ignored files besides regenerable artifacts: a reclaim loses nothing the branch and bundle do not keep.\n\n")
	} else {
		fmt.Fprintf(&b, "Ignored files a reclaim would delete (not in the bundle):\n\n")
		for _, path := range otherIgnored {
			fmt.Fprintf(&b, "- `%s`\n", path)
		}
		fmt.Fprintf(&b, "\n")
	}
	fmt.Fprintf(&b, "## Options\n\n- **%s**: remove the worktree. The branch, the salvage patches and the manifest stay.\n- **%s**: change nothing. You are asked again only if the worktree changes.\n\n", AnswerReclaim, AnswerKeep)
	fmt.Fprintf(&b, "## Recommendation\n\n%s\n\n", recommend)
	fmt.Fprintf(&b, "## Evidence\n\nhostctl acts on an answer only while the worktree is unchanged since this ask and for a bounded time after you answer. Any change voids it and asks again.\n")
	return Ask{Title: title, Body: b.String(), SubjectRef: subject, Recommend: recommend, Recovery: item.Recovery, StateDigest: item.StateDigest, Head: item.Head, Branch: item.Branch}
}

func shortID(head string) string {
	if len(head) > 12 {
		return head[:12]
	}
	return head
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
