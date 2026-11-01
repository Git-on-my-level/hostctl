package judgment

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"hostctl/internal/boundedexec"
)

// Publisher adapters a prescription may name. agentctl resolves harness,
// model and provider from a reviewed selector; omp is the legacy adapter whose
// provider and model are fixed here.
const (
	AdapterAgentctl = "agentctl"
	AdapterOMP      = "omp"
)

// legacyPublisher is the only identity the legacy omp adapter may attest.
var legacyPublisher = Publisher{Provider: "zai", Model: "glm-5.3-flash"}

// Selector is the agent-supervisor selector a prescription supplies. hostctl
// passes it through; it never chooses a model itself.
type Selector struct {
	Family  string `json:"family,omitempty"`
	Model   string `json:"model,omitempty"`
	Harness string `json:"harness,omitempty"`
	Version string `json:"version,omitempty"`
}

// Contract says which adapter publishes model verdicts for a class and which
// attested identities its documents may carry. The zero value is the legacy
// omp contract, so classes that prescribe no publisher behave as before.
type Contract struct {
	Adapter  string
	Selector Selector
}

func (c Contract) adapter() string {
	if c.Adapter == "" {
		return AdapterOMP
	}
	return c.Adapter
}

// agentctlProviderPrefix marks an identity attested by agentctl's resolution.
const agentctlProviderPrefix = "agentctl:"

// Accepts reports whether a document's attested model publisher satisfies
// this contract. Host-only documents are judged separately by the reader.
func (c Contract) Accepts(p Publisher) bool {
	switch c.adapter() {
	case AdapterOMP:
		return p == legacyPublisher
	case AdapterAgentctl:
		harness, ok := strings.CutPrefix(p.Provider, agentctlProviderPrefix)
		if !ok || harness == "" || p.Model == "" {
			return false
		}
		return (c.Selector.Harness == "" || c.Selector.Harness == harness) && (c.Selector.Model == "" || c.Selector.Model == p.Model)
	}
	return false
}

// Available is a readiness precondition only: the adapter's executable can be
// found. A fresh verified run remains the runtime proof.
func (c Contract) Available() bool {
	switch c.adapter() {
	case AdapterOMP:
		return ompPath() != ""
	case AdapterAgentctl:
		return agentctlBinary() != ""
	}
	return false
}

// MissingReason names what Available found absent, for findings.
func (c Contract) MissingReason() string {
	if c.adapter() == AdapterAgentctl {
		return "publisher readiness needs agentctl on PATH or in ~/.local/bin and a fresh verified judge run"
	}
	return "publisher readiness needs omp on PATH and a fresh verified judge run"
}

// agentctlBinary is a test seam.
var agentctlBinary = func() string {
	if p, err := exec.LookPath("agentctl"); err == nil {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	p := filepath.Join(home, ".local", "bin", "agentctl")
	if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
		return p
	}
	return ""
}

// agentctlEnvelope is the subset of a `delegate --wait` result the adapter
// trusts. Everything else agentctl reports is ignored.
type agentctlEnvelope struct {
	OK     bool `json:"ok"`
	Result struct {
		State    string `json:"state"`
		Resolved struct {
			Harness  string `json:"harness"`
			Model    string `json:"model"`
			Settings struct {
				Access string `json:"access"`
			} `json:"settings"`
		} `json:"resolved"`
		Outcome struct {
			State   string `json:"state"`
			Content struct {
				Source    string `json:"source"`
				Text      string `json:"text"`
				Truncated bool   `json:"truncated"`
			} `json:"content"`
		} `json:"outcome"`
	} `json:"result"`
	Error *struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		Retryable bool   `json:"retryable"`
	} `json:"error"`
}

// runAgentctl publishes one batch through agentctl. The request always asks
// for read-only access: a judge reads host-derived text and must never hold a
// shell or write tools, so a route that cannot guarantee read-only is refused
// by agentctl before launch, and an envelope not resolved read-only is refused
// here.
func runAgentctl(ctx context.Context, selector Selector, prompt string) ([]Verdict, Publisher, string, error) {
	bin := agentctlBinary()
	if bin == "" {
		return nil, Publisher{}, "judgment_publisher_unavailable", errors.New("publisher executable agentctl must be on PATH or in ~/.local/bin")
	}
	tmp, err := os.MkdirTemp("", "hostctl-judge-*")
	if err != nil {
		return nil, Publisher{}, "judgment_publisher_unavailable", err
	}
	defer os.RemoveAll(tmp)
	// agentctl compares the prompt path against its working root after
	// resolving symlinks, and the platform temp root is often a symlink.
	dir, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		return nil, Publisher{}, "judgment_publisher_unavailable", err
	}
	sum := sha256.Sum256([]byte(prompt + "\x00" + time.Now().UTC().Format(time.RFC3339Nano)))
	request := struct {
		SchemaVersion int    `json:"schema_version"`
		RequestKey    string `json:"request_key"`
		Selector      struct {
			Selector
			Settings struct {
				Access string `json:"access"`
			} `json:"settings"`
		} `json:"selector"`
	}{SchemaVersion: 1, RequestKey: "hostctl-judge-" + hex.EncodeToString(sum[:8])}
	request.Selector.Selector = selector
	request.Selector.Settings.Access = "read_only"
	requestBytes, err := json.Marshal(request)
	if err != nil {
		return nil, Publisher{}, "judgment_publisher_unavailable", err
	}
	requestPath, promptPath := filepath.Join(dir, "request.json"), filepath.Join(dir, "prompt.md")
	if err := os.WriteFile(requestPath, requestBytes, 0o600); err != nil {
		return nil, Publisher{}, "judgment_publisher_unavailable", err
	}
	if err := os.WriteFile(promptPath, []byte(prompt), 0o600); err != nil {
		return nil, Publisher{}, "judgment_publisher_unavailable", err
	}
	bound, agentTimeout := agentctlBounds(ctx, time.Now())
	stdout, _, runErr := boundedexec.RunSeparate(ctx, dir, os.Environ(), bound, MaxDocument, bin,
		"--output", "json", "delegate", "--request-file", requestPath, "--prompt-file", promptPath, "--cwd", dir, "--wait", "--timeout", agentTimeout.String())
	if errors.Is(runErr, boundedexec.ErrOutputLimit) || ctx.Err() != nil {
		return nil, Publisher{}, "judgment_publisher_unavailable", publisherFailure(runErr)
	}
	return parseAgentctl(stdout, runErr)
}

// agentctlBounds keeps agentctl's own timeout inside the caller's deadline, so
// agentctl stops its agent and reports before hostctl kills the process.
func agentctlBounds(ctx context.Context, now time.Time) (time.Duration, time.Duration) {
	bound := 12 * time.Minute
	if deadline, ok := ctx.Deadline(); ok && deadline.Sub(now) < bound {
		bound = deadline.Sub(now)
	}
	agent := (bound - 15*time.Second).Truncate(time.Second)
	if agent < 10*time.Second {
		agent = 10 * time.Second
	}
	return bound, agent
}

// parseAgentctl turns a delegate envelope into verdicts and an attested
// identity. Exit status alone is never trusted: the envelope must say ok,
// completed, read-only, with an untruncated assistant result.
func parseAgentctl(stdout []byte, runErr error) ([]Verdict, Publisher, string, error) {
	var env agentctlEnvelope
	if err := json.Unmarshal(stdout, &env); err != nil {
		if runErr != nil {
			return nil, Publisher{}, "judgment_publisher_unavailable", publisherFailure(runErr)
		}
		return nil, Publisher{}, "judgment_publisher_unavailable", errors.New("agentctl returned no readable envelope")
	}
	if !env.OK || env.Error != nil {
		message := "agentctl delegation failed"
		code := ""
		retryable := false
		if env.Error != nil {
			message, code, retryable = env.Error.Message, env.Error.Code, env.Error.Retryable
		}
		provider := providerError(message)
		lowered := strings.ToLower(code + " " + message)
		if retryable && (strings.Contains(lowered, "capacity") || strings.Contains(lowered, "rate") || strings.Contains(lowered, "quota")) {
			provider.RateLimited = true
			return nil, Publisher{}, "judgment_publisher_rate_limited", provider
		}
		return nil, Publisher{}, "judgment_publisher_unavailable", provider
	}
	r := env.Result
	observed := Publisher{}
	if r.Resolved.Harness != "" && r.Resolved.Model != "" {
		observed = Publisher{Provider: agentctlProviderPrefix + r.Resolved.Harness, Model: r.Resolved.Model}
	}
	if r.Resolved.Settings.Access != "read_only" {
		return nil, observed, "judgment_publisher_model_mismatch", &modelMismatch{}
	}
	if observed == (Publisher{}) {
		return nil, observed, "judgment_publisher_unavailable", errors.New("agentctl attested no harness or model")
	}
	if r.State != "completed" || r.Outcome.State != "completed" || r.Outcome.Content.Truncated || r.Outcome.Content.Source != "assistant_terminal_result" || r.Outcome.Content.Text == "" {
		return nil, observed, "judgment_publisher_unavailable", fmt.Errorf("agentctl delegation did not complete with an untruncated assistant result (state %q)", r.Outcome.State)
	}
	verdicts, err := parseVerdictText(r.Outcome.Content.Text)
	return verdicts, observed, parseFailureCode(err), err
}
