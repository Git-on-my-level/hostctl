// Package review implements the operator-confirmation path for
// `eligibility: review` policy classes.
//
// A review class is the prescription saying "these are safe by every rule I
// can state, and a person still decides". Until now that sentence had no
// second half: plan skipped review classes entirely, so the only way to act on
// a reviewed candidate was to edit the prescription to `auto` — which is the
// blunt instrument the eligibility distinction exists to avoid, and which
// approves every future candidate the class will ever match rather than the
// eight on the table today.
//
// The second half is a document. `storage review` issues one naming exactly the
// candidates that passed every gate and were held only by the review rule.
// A person marks the ones they approve and signs it. `storage plan
// --acknowledgement` reads it back and plans those candidates, recording who
// approved what in the frozen plan artifact, where it is bound by the plan
// digest and survives into the journal.
//
// Three bindings make an acknowledgement mean what it said when it was signed:
//
//   - the prescription digest and the class selector digest, because approval
//     was given under a set of rules and is void if the rules moved;
//   - each candidate's device and inode, because approval was given for the
//     directory that was there, not for the path — a path can be reused by an
//     entirely different worktree between review and plan;
//   - an expiry, because a signature that never goes stale eventually approves
//     a host nobody has looked at in months.
//
// None of this replaces a gate. The class's gates are re-evaluated at plan time
// and re-checked per target at apply time exactly as for an auto class; an
// acknowledged candidate that has since become dirty, unsynced, or claimed is
// not planned. An acknowledgement only supplies the one thing the host cannot
// derive: a person said yes to this.
package review

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/strictjson"
)

const maxAcknowledgementBytes = 16 << 20

// Protocol is the only acknowledgement schema plan accepts.
const Protocol = "review-acknowledgement-v1"

// Lifetime is how long an issued acknowledgement may be presented to plan.
// A review is a sitting, and re-issuing is one read-only command; the identity
// binding is what carries the safety, and this bounds how long a signature
// nobody has revisited keeps authorising removals.
const Lifetime = 24 * time.Hour

// The registered codes for every way an acknowledgement can fail to authorise
// anything. Each names a different thing for the operator to do.
const (
	CodeUnreadable   = "review_acknowledgement_unreadable"
	CodeMalformed    = "review_acknowledgement_malformed"
	CodeExpired      = "review_acknowledgement_expired"
	CodeUnbound      = "review_acknowledgement_unbound"
	CodeUnattributed = "review_acknowledgement_unattributed"
)

// Error carries a registered code and populated details to the caller that
// turns it into an envelope. A refusal that cannot say which binding failed
// forces the operator to guess between "the prescription moved", "the class
// selector moved", and "this is the wrong host".
type Error struct {
	Code    string
	Message string
	Details map[string]any
}

func (e *Error) Error() string { return e.Message }

func fail(code, message string, details map[string]any) *Error {
	return &Error{Code: code, Message: message, Details: details}
}

// Identity is a candidate's filesystem identity at the moment it was reviewed.
// A path is a name; this is the thing the name pointed at.
type Identity struct {
	Device string `json:"device"`
	Inode  string `json:"inode"`
}

// Candidate is one reviewable candidate and the operator's answer for it.
type Candidate struct {
	Path       string   `json:"path"`
	Identifier string   `json:"identifier"`
	SizeBytes  int64    `json:"size_bytes"`
	AgeAt      string   `json:"age_at"`
	Identity   Identity `json:"identity"`
	// GatesPassed is the evidence the operator is being asked to accept. It is
	// in the document rather than in a separate report so the signed artifact
	// carries what was on screen when it was signed.
	GatesPassed []string `json:"gates_passed"`
	// Acknowledged is the whole point of the document, and defaults to false.
	// An issued document authorises nothing until a person edits it.
	Acknowledged bool `json:"acknowledged"`
}

// Document is a review-acknowledgement-v1 document.
type Document struct {
	Protocol           string `json:"protocol"`
	Class              string `json:"class"`
	HostID             string `json:"host_id"`
	PrescriptionDigest string `json:"prescription_digest"`
	SelectorDigest     string `json:"selector_digest"`
	IssuedAt           string `json:"issued_at"`
	ExpiresAt          string `json:"expires_at"`
	// IssuedBy is who ran `storage review`. AcknowledgedBy is who approved,
	// and hostctl never fills it in: the run that issues the sheet is not the
	// act of approving it, and a pre-filled signature would record the wrong
	// person whenever those differ.
	IssuedBy       string      `json:"issued_by"`
	AcknowledgedBy string      `json:"acknowledged_by"`
	Candidates     []Candidate `json:"candidates"`
}

// Issued is one candidate as `storage review` needs it: the eval report's
// retained entry plus the gate evidence for it.
type Issued struct {
	Path        string
	Identifier  string
	SizeBytes   int64
	AgeAt       string
	GatesPassed []string
}

// Issue builds an unsigned acknowledgement for one class. Every candidate is
// stamped with the identity it has right now, so a later plan can tell whether
// it is still looking at the thing that was reviewed.
func Issue(className, hostID, prescriptionDigest, selectorDigest string, candidates []Issued, now time.Time) (Document, error) {
	document := Document{
		Protocol: Protocol, Class: className, HostID: hostID,
		PrescriptionDigest: prescriptionDigest, SelectorDigest: selectorDigest,
		IssuedAt:   now.UTC().Format(time.RFC3339),
		ExpiresAt:  now.UTC().Add(Lifetime).Format(time.RFC3339),
		IssuedBy:   invokingAccount(),
		Candidates: []Candidate{},
	}
	for _, candidate := range candidates {
		identity, err := IdentityOf(candidate.Path)
		if err != nil {
			// A candidate that vanished between evaluation and issue is not an
			// error; it is one fewer thing to review.
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return Document{}, fmt.Errorf("candidate %s could not be identified: %w", candidate.Path, err)
		}
		gates := candidate.GatesPassed
		if gates == nil {
			gates = []string{}
		}
		document.Candidates = append(document.Candidates, Candidate{
			Path: candidate.Path, Identifier: candidate.Identifier,
			SizeBytes: candidate.SizeBytes, AgeAt: candidate.AgeAt,
			Identity: identity, GatesPassed: gates, Acknowledged: false,
		})
	}
	sort.Slice(document.Candidates, func(i, j int) bool { return document.Candidates[i].Path < document.Candidates[j].Path })
	return document, nil
}

// IdentityOf reads a path's device and inode without following symlinks.
func IdentityOf(path string) (Identity, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return Identity{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return Identity{}, fmt.Errorf("lstat identity unavailable on this platform")
	}
	return Identity{Device: strconv.FormatUint(uint64(stat.Dev), 10), Inode: strconv.FormatUint(uint64(stat.Ino), 10)}, nil
}

// Binding is a validated acknowledgement, reduced to what plan needs: who
// signed, what they signed, and which candidates it authorises.
type Binding struct {
	Class          string
	AcknowledgedBy string
	IssuedAt       string
	DocumentDigest string
	// Approved maps candidate path to the identity that was approved.
	Approved map[string]Identity
}

func readAcknowledgementFile(path string) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("acknowledgement path is not a regular file")
	}
	if info.Size() > maxAcknowledgementBytes {
		return nil, fmt.Errorf("acknowledgement exceeds %d bytes", maxAcknowledgementBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxAcknowledgementBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxAcknowledgementBytes {
		return nil, fmt.Errorf("acknowledgement exceeds %d bytes", maxAcknowledgementBytes)
	}
	return data, nil
}

// Load reads and validates one acknowledgement document, without binding it to
// a class. Every rejection is fail-closed: a document that cannot be fully
// trusted authorises nothing rather than authorising the part that parsed.
func Load(path string) (Document, *Error) {
	data, err := readAcknowledgementFile(path)
	if err != nil {
		code, message := CodeUnreadable, "the acknowledgement could not be read"
		if errors.Is(err, fs.ErrNotExist) {
			message = "no acknowledgement exists at that path"
		}
		return Document{}, fail(code, message, map[string]any{"acknowledgement": path, "error": err.Error()})
	}
	var document Document
	if err := strictjson.Decode(data, &document); err != nil {
		return Document{}, fail(CodeMalformed, "the acknowledgement is not valid JSON", map[string]any{"acknowledgement": path, "defect": err.Error()})
	}
	if defect := document.defects(); defect != "" {
		return Document{}, fail(CodeMalformed, "the acknowledgement does not conform to "+Protocol, map[string]any{"acknowledgement": path, "defect": defect})
	}
	return document, nil
}

func (d Document) defects() string {
	if d.Protocol != Protocol {
		return fmt.Sprintf("declares protocol %q, want %q", d.Protocol, Protocol)
	}
	for _, required := range []struct{ name, value string }{
		{"class", d.Class},
		{"host_id", d.HostID},
		{"prescription_digest", d.PrescriptionDigest},
		{"selector_digest", d.SelectorDigest},
		{"issued_at", d.IssuedAt},
		{"expires_at", d.ExpiresAt},
	} {
		if strings.TrimSpace(required.value) == "" {
			return "omits " + required.name
		}
	}
	for _, stamp := range []struct{ name, value string }{{"issued_at", d.IssuedAt}, {"expires_at", d.ExpiresAt}} {
		if _, err := time.Parse(time.RFC3339, stamp.value); err != nil {
			return fmt.Sprintf("%s %q is not an RFC 3339 timestamp", stamp.name, stamp.value)
		}
	}
	if d.Candidates == nil {
		return "omits candidates; an omitted list is not an empty one"
	}
	seen := map[string]bool{}
	for index, candidate := range d.Candidates {
		if !filepath.IsAbs(candidate.Path) {
			return fmt.Sprintf("candidates[%d] path %q is not absolute", index, candidate.Path)
		}
		if seen[filepath.Clean(candidate.Path)] {
			return fmt.Sprintf("candidates[%d] repeats path %q; one path cannot carry two answers", index, candidate.Path)
		}
		seen[filepath.Clean(candidate.Path)] = true
		if candidate.Identity.Device == "" || candidate.Identity.Inode == "" {
			return fmt.Sprintf("candidates[%d] %q carries no filesystem identity, so approval cannot be bound to what was reviewed", index, candidate.Path)
		}
	}
	return ""
}

// Bind checks an acknowledgement against the host, the prescription, and the
// class it names, and reduces it to the set of approved candidates.
//
// selectorDigest is the class's current selector digest. Approval was given
// under a set of selection and safety rules; if those moved, the operator
// approved a different question and the document is void rather than
// partially honoured.
func Bind(document Document, className, hostID, prescriptionDigest, selectorDigest string, now time.Time) (Binding, *Error) {
	base := map[string]any{"acknowledgement_class": document.Class, "class": className}
	if document.Class != className {
		return Binding{}, fail(CodeUnbound, "the acknowledgement was issued for a different policy class", base)
	}
	for _, check := range []struct{ name, want, got string }{
		{"host_id", hostID, document.HostID},
		{"prescription_digest", prescriptionDigest, document.PrescriptionDigest},
		{"selector_digest", selectorDigest, document.SelectorDigest},
	} {
		if check.want != check.got {
			details := map[string]any{"class": className, "binding": check.name, "expected": check.want, "acknowledged": check.got}
			message := "the acknowledgement was issued against a different prescription, so it approved a different question"
			if check.name == "host_id" {
				message = "the acknowledgement was issued on a different host"
			}
			return Binding{}, fail(CodeUnbound, message, details)
		}
	}
	expires, _ := time.Parse(time.RFC3339, document.ExpiresAt)
	if !now.Before(expires) {
		return Binding{}, fail(CodeExpired, "the acknowledgement is past its own expiry", map[string]any{
			"class": className, "issued_at": document.IssuedAt, "expires_at": document.ExpiresAt,
			"observed_at": now.UTC().Format(time.RFC3339), "lifetime_hours": int64(Lifetime.Hours()),
		})
	}

	binding := Binding{Class: className, AcknowledgedBy: strings.TrimSpace(document.AcknowledgedBy), IssuedAt: document.IssuedAt, Approved: map[string]Identity{}}
	for _, candidate := range document.Candidates {
		if candidate.Acknowledged {
			binding.Approved[filepath.Clean(candidate.Path)] = candidate.Identity
		}
	}
	if len(binding.Approved) > 0 && binding.AcknowledgedBy == "" {
		return Binding{}, fail(CodeUnattributed, "the acknowledgement approves candidates but names nobody who approved them", map[string]any{
			"class": className, "acknowledged_candidates": len(binding.Approved),
		})
	}
	digest, err := Digest(document)
	if err != nil {
		return Binding{}, fail(CodeMalformed, "the acknowledgement could not be digested", map[string]any{"class": className, "defect": err.Error()})
	}
	binding.DocumentDigest = digest
	return binding, nil
}

// Rejection is one approved candidate this run declined to act on.
type Rejection struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Restrict reduces a binding to the approved candidates that are still
// reviewable right now and still have the identity that was approved.
// reviewable is the class's currently review-retained candidate paths, so a
// candidate that has since gone dirty, unsynced, or claimed drops out here
// rather than being planned on the strength of an older gate answer.
//
// Every drop is returned. An operator who approved eight and got seven must be
// told which one and why, or the difference between "hostctl declined" and "I
// mis-edited the sheet" is invisible.
func (b Binding) Restrict(reviewable []string) (Binding, []Rejection) {
	available := map[string]bool{}
	for _, path := range reviewable {
		available[filepath.Clean(path)] = true
	}
	restricted := Binding{Class: b.Class, AcknowledgedBy: b.AcknowledgedBy, IssuedAt: b.IssuedAt, DocumentDigest: b.DocumentDigest, Approved: map[string]Identity{}}
	rejections := []Rejection{}
	for _, path := range sortedKeys(b.Approved) {
		approved := b.Approved[path]
		if !available[path] {
			rejections = append(rejections, Rejection{path, "the candidate no longer passes every gate of its class, or is no longer matched by it"})
			continue
		}
		current, err := IdentityOf(path)
		if err != nil {
			rejections = append(rejections, Rejection{path, fmt.Sprintf("could not be identified at plan time: %v", err)})
			continue
		}
		if current != approved {
			rejections = append(rejections, Rejection{path, fmt.Sprintf("is device %s inode %s but was approved as device %s inode %s; the path now names a different directory", current.Device, current.Inode, approved.Device, approved.Inode)})
			continue
		}
		restricted.Approved[path] = approved
	}
	return restricted, rejections
}

func sortedKeys(m map[string]Identity) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// Digest identifies the exact document that was presented, so the frozen plan
// records the artifact an operator signed rather than a summary of it.
func Digest(document Document) (string, error) {
	data, err := json.Marshal(document)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// invokingAccount names the account that issued the sheet. It is provenance,
// not authentication: the signature that matters is the one a person types
// into acknowledged_by.
func invokingAccount() string {
	current, err := user.Current()
	if err != nil || current.Username == "" {
		return "uid:" + strconv.Itoa(os.Getuid())
	}
	return current.Username
}
