package recovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/strictjson"
)

// AuthorityExchange is the generic review authority: hostctl writes asks to a
// file in a prescribed directory and reads answers any decider writes beside
// it (SPEC §11.6, hostctl-review-exchange/1). It names no tool.
const AuthorityExchange = "exchange"

// Exchange file names and schemas, fixed by the contract.
const (
	ExchangeAsksFile    = "asks.json"
	ExchangeAnswersFile = "answers.json"
	AsksSchema          = "hostctl-review-asks/1"
	AnswersSchema       = "hostctl-review-answers/1"
	// ExchangeAsker is the requester every exchange ask records. A decision
	// whose responder is the asker is never attributable.
	ExchangeAsker = "hostctl"
	// exchangeAskPrefix marks ask ids this reader issued.
	exchangeAskPrefix = "exchange:"
	// MaxAnswersBytes bounds the decider-written file.
	MaxAnswersBytes = 1 << 20
	// maxAsksBytes bounds hostctl's own asks file when it is read back.
	maxAsksBytes = 64 << 20
)

// Assurance of a review authority's responder attribution. Two authorities
// that both "answer" differ here, so a reader can tell them apart without
// reading source.
const (
	// AssuranceAuthorityRecorded: the authority itself records who answered.
	AssuranceAuthorityRecorded = "authority_recorded_responder"
	// AssuranceFileOwner: the responder is self-declared by whoever can write
	// the answers file as the hostctl user.
	AssuranceFileOwner = "self_declared_responder_file_owner"
)

// AuthorityAssurance names the responder attribution a shipped authority
// gives, or "" for an authority this build does not ship.
func AuthorityAssurance(authorityID string) string {
	switch authorityID {
	case AuthorityANX:
		return AssuranceAuthorityRecorded
	case AuthorityExchange:
		return AssuranceFileOwner
	}
	return ""
}

// ExchangeAsk is one open request in asks.json.
type ExchangeAsk struct {
	AskID       string `json:"ask_id"`
	Recovery    string `json:"recovery"`
	StateDigest string `json:"state_digest"`
	Head        string `json:"head"`
	Branch      string `json:"branch"`
	Title       string `json:"title"`
	Body        string `json:"body"`
	Recommend   string `json:"recommend"`
	AskedAt     string `json:"asked_at"`
}

// ExchangeAsks is the document hostctl writes.
type ExchangeAsks struct {
	Schema      string        `json:"schema"`
	GeneratedAt string        `json:"generated_at"`
	Asker       string        `json:"asker"`
	Options     []string      `json:"options"`
	Asks        []ExchangeAsk `json:"asks"`
}

// ExchangeAnswer is one decider statement in answers.json.
type ExchangeAnswer struct {
	AskID      string `json:"ask_id"`
	Outcome    string `json:"outcome"`
	Answer     string `json:"answer,omitempty"`
	Responder  string `json:"responder"`
	AnsweredAt string `json:"answered_at"`
}

// ExchangeAnswers is the document a decider writes.
type ExchangeAnswers struct {
	Schema  string           `json:"schema"`
	Answers []ExchangeAnswer `json:"answers"`
}

// Exchange files asks into Dir and reads answers from it. Answers are read
// once per value, so one review pass sees one consistent answers document.
type Exchange struct {
	Dir string
	// SalvageRoot is the root this review is about. The exchange directory
	// must not resolve inside it, through symlinks or otherwise: filing an
	// ask replaces asks.json, which must never be salvaged content.
	SalvageRoot string
	Now         func() time.Time

	loaded  bool
	answers map[string]ExchangeAnswer
	loadErr error
}

func (e *Exchange) now() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

// File records one ask in asks.json, replacing any earlier ask about the same
// recovery and dropping asks whose recovery no longer exists. An unreadable
// asks file is never overwritten: it is reported and nothing is asked.
func (e *Exchange) File(_ context.Context, ask Ask) (string, string, error) {
	if !canonicalAbsolute(ask.Recovery) || ask.StateDigest == "" {
		return "", "", errors.New("review exchange ask has no recovery binding")
	}
	now := e.now()
	at := now.Format(time.RFC3339Nano)
	sum := sha256.Sum256([]byte(ask.Recovery + "\x00" + ask.StateDigest + "\x00" + at))
	id := exchangeAskPrefix + hex.EncodeToString(sum[:16])
	// Judge where the directory would land before making it: creating it and
	// refusing afterwards would already have written into the salvage root.
	prospective, err := resolveProspective(e.Dir)
	if err != nil {
		return "", "", err
	}
	if err := e.outsideSalvageRoot(prospective); err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(e.Dir, 0o700); err != nil {
		return "", "", err
	}
	dir, err := e.resolvedDir()
	if err != nil {
		return "", "", err
	}
	path := filepath.Join(dir, ExchangeAsksFile)
	current, err := ReadExchangeAsks(path)
	if err != nil {
		return "", "", err
	}
	kept := []ExchangeAsk{}
	for _, open := range current.Asks {
		if open.Recovery == ask.Recovery {
			continue
		}
		if _, err := os.Lstat(open.Recovery); errors.Is(err, os.ErrNotExist) {
			continue
		}
		kept = append(kept, open)
	}
	kept = append(kept, ExchangeAsk{AskID: id, Recovery: ask.Recovery, StateDigest: ask.StateDigest, Head: ask.Head, Branch: ask.Branch, Title: ask.Title, Body: ask.Body, Recommend: ask.Recommend, AskedAt: at})
	if len(kept) > MaxItems {
		return "", "", fmt.Errorf("review exchange holds more than %d open asks", MaxItems)
	}
	doc := ExchangeAsks{Schema: AsksSchema, GeneratedAt: at, Asker: ExchangeAsker, Options: []string{AnswerReclaim, AnswerKeep}, Asks: kept}
	if err := writeExchangeAsks(path, doc); err != nil {
		return "", "", err
	}
	return id, ExchangeAsker, nil
}

// Read reports the decider's current answer to one ask. No answers file, or
// no entry for this ask, is pending: the decider has not answered. An answers
// file that cannot be trusted is an error, never an empty answer.
func (e *Exchange) Read(_ context.Context, askID string) (Answer, error) {
	if !e.loaded {
		e.loaded = true
		e.answers, e.loadErr = nil, nil
		dir, err := e.resolvedDir()
		if errors.Is(err, os.ErrNotExist) {
			e.answers = map[string]ExchangeAnswer{}
		} else if err != nil {
			e.loadErr = err
		} else {
			e.answers, e.loadErr = loadExchangeAnswers(filepath.Join(dir, ExchangeAnswersFile))
		}
	}
	if e.loadErr != nil {
		return Answer{}, e.loadErr
	}
	answer, ok := e.answers[askID]
	if !ok {
		return Answer{Outcome: OutcomePending}, nil
	}
	if answer.Outcome == OutcomeClosed {
		return Answer{Outcome: OutcomeClosed}, nil
	}
	at, _ := time.Parse(time.RFC3339Nano, answer.AnsweredAt)
	return Answer{Outcome: OutcomeAnswered, Text: answer.Answer, Responder: answer.Responder, At: at.UTC().Format(time.RFC3339Nano)}, nil
}

// resolvedDir resolves the exchange directory immediately before use and
// refuses it when it resolves to, or inside, the resolved salvage root.
func (e *Exchange) resolvedDir() (string, error) {
	dir, err := filepath.EvalSymlinks(e.Dir)
	if err != nil {
		return "", err
	}
	if err := e.outsideSalvageRoot(dir); err != nil {
		return "", err
	}
	return dir, nil
}

// outsideSalvageRoot refuses a symlink-resolved directory that is the salvage
// root or lies below it. A salvage root that does not exist yet is judged
// where it would be created, so nothing is written there ahead of it.
func (e *Exchange) outsideSalvageRoot(dir string) error {
	if e.SalvageRoot == "" {
		return nil
	}
	root, err := resolveProspective(e.SalvageRoot)
	if err != nil {
		return fmt.Errorf("review exchange cannot verify it lies outside the salvage root: %w", err)
	}
	if rel, relErr := filepath.Rel(root, dir); relErr != nil || rel == "." || filepath.IsLocal(rel) {
		return errors.New("review exchange directory resolves inside the salvage root it reviews")
	}
	return nil
}

// resolveProspective reports where path would be once created: its deepest
// existing ancestor resolved through symlinks, plus the components still
// missing. A dangling symlink on the way is refused, since where it would land
// cannot be read from the filesystem.
func resolveProspective(path string) (string, error) {
	missing := ""
	for current := path; ; {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			return filepath.Join(resolved, missing), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if _, statErr := os.Lstat(current); statErr == nil {
			return "", fmt.Errorf("review exchange directory passes through a dangling symlink at %s", current)
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return "", statErr
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", err
		}
		missing = filepath.Join(filepath.Base(current), missing)
		current = parent
	}
}

func loadExchangeAnswers(path string) (map[string]ExchangeAnswer, error) {
	data, err := readOwnedPrivate(path, MaxAnswersBytes)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]ExchangeAnswer{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("review exchange answers are unreadable: %w", err)
	}
	doc, err := ParseExchangeAnswers(data)
	if err != nil {
		return nil, err
	}
	out := make(map[string]ExchangeAnswer, len(doc.Answers))
	for _, a := range doc.Answers {
		out[a.AskID] = a
	}
	return out, nil
}

// ParseExchangeAnswers decodes and validates a decider's answers document.
// Every refusal names what is wrong; nothing is partially accepted.
func ParseExchangeAnswers(data []byte) (ExchangeAnswers, error) {
	var doc ExchangeAnswers
	if err := strictjson.Decode(data, &doc); err != nil {
		return ExchangeAnswers{}, fmt.Errorf("review exchange answers are malformed or carry unknown fields: %w", err)
	}
	if doc.Schema != AnswersSchema {
		return ExchangeAnswers{}, fmt.Errorf("review exchange answers schema %q is not %q", doc.Schema, AnswersSchema)
	}
	if doc.Answers == nil {
		return ExchangeAnswers{}, errors.New("review exchange answers must list answers, even when empty")
	}
	if len(doc.Answers) > MaxItems {
		return ExchangeAnswers{}, fmt.Errorf("review exchange answers list more than %d answers", MaxItems)
	}
	seen := map[string]bool{}
	for i, a := range doc.Answers {
		where := fmt.Sprintf("review exchange answer %d", i)
		if !strings.HasPrefix(a.AskID, exchangeAskPrefix) || len(a.AskID) == len(exchangeAskPrefix) {
			return ExchangeAnswers{}, fmt.Errorf("%s names no exchange ask", where)
		}
		if seen[a.AskID] {
			return ExchangeAnswers{}, fmt.Errorf("%s repeats ask %s", where, a.AskID)
		}
		seen[a.AskID] = true
		if strings.TrimSpace(a.Responder) == "" {
			return ExchangeAnswers{}, fmt.Errorf("%s names no responder", where)
		}
		if _, err := parseUTC(a.AnsweredAt); err != nil {
			return ExchangeAnswers{}, fmt.Errorf("%s answered_at is not a UTC timestamp", where)
		}
		switch a.Outcome {
		case OutcomeAnswered:
			if strings.TrimSpace(a.Answer) == "" {
				return ExchangeAnswers{}, fmt.Errorf("%s is answered without an answer", where)
			}
		case OutcomeClosed:
			if a.Answer != "" {
				return ExchangeAnswers{}, fmt.Errorf("%s is closed but carries an answer", where)
			}
		default:
			return ExchangeAnswers{}, fmt.Errorf("%s outcome %q is not answered or closed", where, a.Outcome)
		}
	}
	return doc, nil
}

// ReadExchangeAsks loads hostctl's own asks file. Missing is empty; anything
// else unreadable is an error.
func ReadExchangeAsks(path string) (ExchangeAsks, error) {
	data, err := readOwnedPrivate(path, maxAsksBytes)
	if errors.Is(err, os.ErrNotExist) {
		return ExchangeAsks{Schema: AsksSchema, Asker: ExchangeAsker, Asks: []ExchangeAsk{}}, nil
	}
	if err != nil {
		return ExchangeAsks{}, fmt.Errorf("review exchange asks are unreadable: %w", err)
	}
	var doc ExchangeAsks
	if err := strictjson.Decode(data, &doc); err != nil {
		return ExchangeAsks{}, fmt.Errorf("review exchange asks are malformed: %w", err)
	}
	if doc.Schema != AsksSchema || doc.Asker != ExchangeAsker || doc.Asks == nil {
		return ExchangeAsks{}, errors.New("review exchange asks are not a hostctl asks document")
	}
	return doc, nil
}

func writeExchangeAsks(path string, doc ExchangeAsks) error {
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if int64(len(data)) > maxAsksBytes {
		return fmt.Errorf("review exchange asks exceed %d bytes", maxAsksBytes)
	}
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing to replace non-regular review exchange asks %s", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".asks-*.json")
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

// readOwnedPrivate reads a regular file, never through a symlink, owned by
// this user and not readable or writable by anyone else, within limit bytes.
// Ownership is the exchange's trust boundary: only someone who can act as
// the hostctl user can answer for it.
func readOwnedPrivate(path string, limit int64) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return nil, os.ErrNotExist
		}
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	owner, ok := st.Sys().(*syscall.Stat_t)
	switch {
	case !st.Mode().IsRegular():
		return nil, errors.New("not a regular file")
	case !ok || int(owner.Uid) != os.Geteuid():
		return nil, errors.New("not owned by the hostctl user")
	case st.Mode().Perm()&0o077 != 0:
		return nil, errors.New("group or other permission bits are set; the file must be mode 0600")
	case st.Size() > limit:
		return nil, fmt.Errorf("larger than %d bytes", limit)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("larger than %d bytes", limit)
	}
	return data, nil
}

// AuthorityFor builds the shipped authority a prescription names.
func AuthorityFor(authorityID, workspace, exchangeDir, salvageRoot string, now func() time.Time) (Authority, error) {
	switch authorityID {
	case AuthorityANX:
		return ANX{Workspace: workspace}, nil
	case AuthorityExchange:
		return &Exchange{Dir: exchangeDir, SalvageRoot: salvageRoot, Now: now}, nil
	}
	return nil, fmt.Errorf("review authority %q is not shipped by this build", authorityID)
}
