package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
)

// AuthorityANX is the shipped reader for the anx decision service, an
// optional integration. AuthorityExchange is the tool-neutral authority.
const AuthorityANX = "anx"

// Offered answers. A response authorises a decision only when it is exactly
// one of these, ignoring case and surrounding space; anything else is unclear.
const (
	AnswerReclaim = "Reclaim"
	AnswerKeep    = "Keep"
)

// DecisionFor maps an answer to a decision, or "" when it is not offered.
func DecisionFor(text string) string {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case strings.ToLower(AnswerReclaim):
		return DecisionReclaim
	case strings.ToLower(AnswerKeep):
		return DecisionKeep
	}
	return ""
}

// Ask is one review request.
type Ask struct {
	Title, Body, SubjectRef string
	Recommend               string
	// Recovery, StateDigest, Head and Branch bind the ask to the recovery it
	// is about. An authority that keeps its own record (the exchange) uses
	// them; anx receives the same facts in Body.
	Recovery, StateDigest, Head, Branch string
}

// Answer is what the authority says about one request now.
type Answer struct {
	Outcome   string // OutcomePending, OutcomeAnswered or OutcomeClosed
	Text      string
	Responder string
	At        string
}

// Authority files review requests and reads their answers.
type Authority interface {
	File(ctx context.Context, ask Ask) (askID, askedBy string, err error)
	Read(ctx context.Context, askID string) (Answer, error)
}

// ANX talks to the installed anx CLI with bounded output and time. Only the
// workspace, ask id and the fixed fields below cross the boundary; CLI text
// never enters an envelope.
type ANX struct {
	Workspace string
	// Binary overrides discovery; tests use it.
	Binary string
}

const anxOutputLimit = 256 << 10

func (a ANX) binary() (string, error) {
	if a.Binary != "" {
		return a.Binary, nil
	}
	if path, err := exec.LookPath("anx"); err == nil {
		return path, nil
	}
	// Native supervisors run with a small PATH; anx installs per user.
	if home, err := os.UserHomeDir(); err == nil {
		path := filepath.Join(home, ".local", "bin", "anx")
		if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
			return path, nil
		}
	}
	return "", errors.New("review authority anx was not found on PATH or in ~/.local/bin; anx is an optional integration: prescribe recovery_review.authority_id exchange to review through files instead")
}

// Available reports why this authority cannot be reached, or nil. It is a
// readiness hint for reporting only; a filed ask remains the proof.
func (a ANX) Available() error {
	_, err := a.binary()
	return err
}

func (a ANX) run(ctx context.Context, timeout time.Duration, args ...string) ([]byte, int, error) {
	bin, err := a.binary()
	if err != nil {
		return nil, -1, err
	}
	argv := append([]string{"--json", "--workspace", a.Workspace}, args...)
	stdout, _, err := boundedexec.RunSeparate(ctx, "", os.Environ(), timeout, anxOutputLimit, bin, argv...)
	if err == nil {
		return stdout, 0, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return stdout, exit.ExitCode(), nil
	}
	return nil, -1, errors.New("review authority anx did not complete")
}

// File posts one ask offering exactly the three answers.
func (a ANX) File(ctx context.Context, ask Ask) (string, string, error) {
	body, err := os.CreateTemp("", "hostctl-recovery-ask-*.md")
	if err != nil {
		return "", "", err
	}
	defer os.Remove(body.Name())
	if _, err := body.WriteString(ask.Body); err != nil {
		body.Close()
		return "", "", err
	}
	if err := body.Close(); err != nil {
		return "", "", err
	}
	alts := []string{AnswerReclaim, AnswerKeep}
	args := []string{"ask", ask.Title, "--body-file", body.Name(), "--recommend", ask.Recommend}
	for _, alt := range alts {
		if alt != ask.Recommend {
			args = append(args, "--alt", alt)
		}
	}
	args = append(args, "--subject-ref", ask.SubjectRef, "--delivery", "none")
	out, code, err := a.run(ctx, 60*time.Second, args...)
	if err != nil {
		return "", "", err
	}
	if code != 0 {
		return "", "", fmt.Errorf("review authority anx refused the ask (exit %d)", code)
	}
	var envelope struct {
		OK     bool `json:"ok"`
		Result struct {
			AskID string `json:"ask_id"`
			Body  struct {
				ActorID string `json:"actor_id"`
				Event   struct {
					ID string `json:"id"`
				} `json:"event"`
			} `json:"body"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &envelope); err != nil || !envelope.OK {
		return "", "", errors.New("review authority anx returned no ask")
	}
	id := envelope.Result.AskID
	if id == "" && envelope.Result.Body.Event.ID != "" {
		id = "event:" + envelope.Result.Body.Event.ID
	}
	if !strings.HasPrefix(id, "event:") || envelope.Result.Body.ActorID == "" {
		return "", "", errors.New("review authority anx returned no ask id or requester")
	}
	return id, envelope.Result.Body.ActorID, nil
}

// Read asks for the current answer without waiting for one.
func (a ANX) Read(ctx context.Context, askID string) (Answer, error) {
	out, code, err := a.run(ctx, 30*time.Second, "await", askID, "--timeout", "2s")
	if err != nil {
		return Answer{}, err
	}
	switch code {
	case 0:
	case 8:
		return Answer{Outcome: OutcomePending}, nil
	case 9, 10, 11, 12:
		// Rejected, needs context, withdrawn or expired: no decision.
		return Answer{Outcome: OutcomeClosed}, nil
	default:
		return Answer{}, fmt.Errorf("review authority anx could not read %s (exit %d)", askID, code)
	}
	var envelope struct {
		OK     bool `json:"ok"`
		Result struct {
			AskID     string `json:"ask_id"`
			Outcome   string `json:"outcome"`
			Answer    string `json:"answer"`
			Responder string `json:"responder"`
			Response  struct {
				At string `json:"at"`
			} `json:"response"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &envelope); err != nil || !envelope.OK || envelope.Result.AskID != askID {
		return Answer{}, errors.New("review authority anx returned an unreadable answer")
	}
	r := envelope.Result
	if r.Outcome != "answered" || r.Responder == "" {
		return Answer{Outcome: OutcomeClosed}, nil
	}
	at, err := time.Parse(time.RFC3339Nano, r.Response.At)
	if err != nil {
		return Answer{}, errors.New("review authority anx answer has no time")
	}
	return Answer{Outcome: OutcomeAnswered, Text: r.Answer, Responder: r.Responder, At: at.UTC().Format(time.RFC3339Nano)}, nil
}
