// Package recovery decides what may happen to retained recoveries: whole
// worktrees that judged salvage moved intact into its salvage root because
// they held unique work. hostctl never decides that alone. A named decider
// answers through a prescribed authority, and an answer authorises action only
// while it is attributable, bound to the exact state it judged, and fresh.
package recovery

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/strictjson"
)

// DocumentSchema identifies the review document storage judge writes.
const DocumentSchema = "hostctl-recovery-review/1"

// Decisions about one recovery. A decider chooses reclaim or keep; strip is
// never asked: regenerable artifacts are not unique work, so the prescription
// itself authorises removing them.
const (
	DecisionReclaim = "reclaim" // remove the recovery; branch, patches and manifest stay
	DecisionKeep    = "keep"
	DecisionStrip   = "strip" // recorded for prescription-authorised artifact removal only
)

// PrescriptionDecider names the authority behind an automatic strip.
const PrescriptionDecider = "prescription:regenerable_names"

// Outcomes of one review request.
const (
	OutcomePending  = "pending"  // asked, not yet answered
	OutcomeAnswered = "answered" // answered with one of the offered decisions
	OutcomeUnclear  = "unclear"  // answered, but not with an offered decision
	OutcomeClosed   = "closed"   // rejected, withdrawn or expired without a decision
)

// MaxItems bounds a document. A salvage root holding more recoveries than this
// is reported as a capped run, never silently truncated.
const MaxItems = 5000

const maxDocumentBytes = 64 << 20

// Document is the durable record of review requests and the answers they got.
// It is evidence written by storage judge, not desired state.
type Document struct {
	Schema      string `json:"schema"`
	GeneratedAt string `json:"generated_at"`
	AuthorityID string `json:"authority_id"`
	Workspace   string `json:"workspace"`
	Items       []Item `json:"items"`
}

// Item binds one recovery's state to the review request about it.
type Item struct {
	Recovery         string `json:"recovery"`
	Device           string `json:"device"`
	Inode            string `json:"inode"`
	StateDigest      string `json:"state_digest"`
	Head             string `json:"head"`
	Branch           string `json:"branch"`
	UniqueCommits    int    `json:"unique_commits"`
	CodeBytes        int64  `json:"code_bytes"`
	RegenerableBytes int64  `json:"regenerable_bytes"`
	AskID            string `json:"ask_id,omitempty"`
	AskedBy          string `json:"asked_by,omitempty"`
	AskedAt          string `json:"asked_at,omitempty"`
	Outcome          string `json:"outcome,omitempty"`
	Decision         string `json:"decision,omitempty"`
	DecidedBy        string `json:"decided_by,omitempty"`
	DecidedAt        string `json:"decided_at,omitempty"`
}

// Read loads a document strictly. A missing file is an empty document;
// any other read or validation failure is an error, never an empty answer.
func Read(path string) (Document, error) {
	data, err := readBoundedRegular(path, maxDocumentBytes)
	if errors.Is(err, os.ErrNotExist) {
		return Document{Schema: DocumentSchema, Items: []Item{}}, nil
	}
	if err != nil {
		return Document{}, err
	}
	var doc Document
	if err := strictjson.Decode(data, &doc); err != nil {
		return Document{}, fmt.Errorf("recovery review document is invalid: %w", err)
	}
	if err := doc.Validate(); err != nil {
		return Document{}, err
	}
	return doc, nil
}

// Validate refuses a document a reader could misinterpret.
func (d Document) Validate() error {
	if d.Schema != DocumentSchema {
		return fmt.Errorf("recovery review document schema %q is not %q", d.Schema, DocumentSchema)
	}
	if len(d.Items) > MaxItems {
		return fmt.Errorf("recovery review document has %d items, above %d", len(d.Items), MaxItems)
	}
	seen := map[string]bool{}
	for i, item := range d.Items {
		where := fmt.Sprintf("recovery review item %d", i)
		if !canonicalAbsolute(item.Recovery) || filepath.Base(item.Recovery) != "worktree" {
			return fmt.Errorf("%s names no canonical recovery path", where)
		}
		if seen[item.Recovery] {
			return fmt.Errorf("%s repeats %s", where, item.Recovery)
		}
		seen[item.Recovery] = true
		if !numeric(item.Device) || !numeric(item.Inode) || item.StateDigest == "" || item.Head == "" {
			return fmt.Errorf("%s has no state binding", where)
		}
		if item.UniqueCommits < 0 || item.CodeBytes < 0 || item.RegenerableBytes < 0 {
			return fmt.Errorf("%s has a negative count", where)
		}
		switch item.Outcome {
		case "", OutcomePending, OutcomeUnclear, OutcomeClosed:
			if item.Decision != "" || item.DecidedBy != "" || item.DecidedAt != "" {
				return fmt.Errorf("%s carries a decision without an answered outcome", where)
			}
		case OutcomeAnswered:
			if item.Decision != DecisionReclaim && item.Decision != DecisionKeep {
				return fmt.Errorf("%s decision %q is not offered", where, item.Decision)
			}
			if item.DecidedBy == "" {
				return fmt.Errorf("%s decision names no decider", where)
			}
			if _, err := parseUTC(item.DecidedAt); err != nil {
				return fmt.Errorf("%s decided_at is not a UTC timestamp", where)
			}
		default:
			return fmt.Errorf("%s outcome %q is unknown", where, item.Outcome)
		}
		if item.Outcome != "" && (item.AskID == "" || item.AskedBy == "") {
			return fmt.Errorf("%s has an outcome but no ask", where)
		}
		if item.AskedAt != "" {
			if _, err := parseUTC(item.AskedAt); err != nil {
				return fmt.Errorf("%s asked_at is not a UTC timestamp", where)
			}
		}
	}
	return nil
}

// Write replaces the document atomically with owner-only permissions.
func Write(path string, doc Document) error {
	if err := doc.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if int64(len(data)) > maxDocumentBytes {
		return fmt.Errorf("recovery review document exceeds %d bytes", maxDocumentBytes)
	}
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing to replace non-regular recovery review document %s", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".recovery-review-*.json")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: dir, Err: err}
	}
	d := os.NewFile(uintptr(fd), dir)
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// Live is a recovery's current binding, read immediately before use.
type Live struct {
	Device, Inode, StateDigest string
}

// Authorization is an answered decision that may still be acted on.
type Authorization struct {
	Item
}

// RecordedBy reports whether this document was written under authorityID.
// A missing document and an empty authority match nothing: their answers
// belong to no prescribed authority.
func (d Document) RecordedBy(authorityID string) bool {
	return authorityID != "" && d.AuthorityID == authorityID
}

// Authorize applies the one rule every decision must pass before hostctl acts
// on it: attributable (a decider other than the requester, recorded by the
// authority), bound (identity and state digest unchanged since it was judged),
// and fresh (decided within maxAge and not in the future). Callers must
// already have refused a document that was not RecordedBy the prescribed
// authority. Anything else, including a live read that fails, authorises nothing.
func Authorize(item Item, live Live, liveErr error, now time.Time, maxAge time.Duration) (Authorization, string) {
	if item.Outcome != OutcomeAnswered {
		return Authorization{}, "recovery_unanswered"
	}
	if item.Decision != DecisionReclaim {
		return Authorization{}, "recovery_kept"
	}
	if item.DecidedBy == "" || item.DecidedBy == item.AskedBy {
		return Authorization{}, "recovery_decider_unattributable"
	}
	decided, err := parseUTC(item.DecidedAt)
	if err != nil || decided.After(now.Add(5*time.Minute)) {
		return Authorization{}, "recovery_decision_time_invalid"
	}
	if now.Sub(decided) > maxAge {
		return Authorization{}, "recovery_decision_expired"
	}
	if liveErr != nil {
		return Authorization{}, "recovery_state_unavailable"
	}
	if live.Device != item.Device || live.Inode != item.Inode {
		return Authorization{}, "recovery_identity_changed"
	}
	if live.StateDigest != item.StateDigest {
		return Authorization{}, "recovery_state_changed"
	}
	return Authorization{Item: item}, ""
}

func canonicalAbsolute(path string) bool {
	return path != "/" && filepath.IsAbs(path) && filepath.Clean(path) == path
}

func numeric(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func parseUTC(value string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, err
	}
	if !strings.HasSuffix(value, "Z") {
		return time.Time{}, errors.New("timestamp is not UTC")
	}
	return t, nil
}
