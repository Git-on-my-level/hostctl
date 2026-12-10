package judgment

import "strings"

// Publisher adapters a prescription may name. agentctl resolves harness,
// model and provider from a reviewed selector; omp is the legacy adapter whose
// provider and model are fixed here; host runs no model at all and publishes
// only verdicts hostctl decides from host evidence.
const (
	AdapterAgentctl = "agentctl"
	AdapterOMP      = "omp"
	AdapterHost     = "host"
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

// Name is the prescribed adapter, with omission meaning the legacy adapter.
func (c Contract) Name() string { return c.adapter() }

// HostOnly reports a contract with no model publisher: candidates the host
// cannot decide are retained by an explicit host verdict, never sent anywhere.
func (c Contract) HostOnly() bool { return c.adapter() == AdapterHost }

// agentctlProviderPrefix marks an identity attested by agentctl's resolution.
const agentctlProviderPrefix = "agentctl:"

// Accepts reports whether a document's attested model publisher satisfies
// this contract. Host-only documents are judged separately by the reader, so
// a host contract accepts no model identity at all.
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
// found. A fresh verified run remains the runtime proof. The host adapter has
// no executable.
func (c Contract) Available() bool {
	switch c.adapter() {
	case AdapterOMP:
		return ompPath() != ""
	case AdapterAgentctl:
		return agentctlBinary() != ""
	case AdapterHost:
		return true
	}
	return false
}

// MissingReason names what Available found absent and what a prescription
// can name instead, for findings. Every shipped adapter stays optional: a host
// without either executable can still prescribe adapter host.
func (c Contract) MissingReason() string {
	switch c.adapter() {
	case AdapterAgentctl:
		return "publisher adapter agentctl was not found on PATH or in ~/.local/bin; install agentctl, or prescribe judgment.publisher.adapter host to publish host-decided verdicts only"
	case AdapterOMP:
		return "publisher adapter omp (the default when judgment.publisher is omitted) was not found on PATH, in ~/.bun/bin or in ~/.local/bin; prescribe judgment.publisher.adapter agentctl to judge with a model through the agent supervisor, or judgment.publisher.adapter host to publish host-decided verdicts only"
	}
	return "publisher adapter " + c.adapter() + " is not shipped by this build"
}

// UndecidedByHost records each candidate the host could not decide as an
// explicit host retain. A host-only contract publishes these instead of
// asking a model, so the candidate is visibly looked at and kept rather than
// silently missing from the document.
func UndecidedByHost(evidence []Evidence) []Verdict {
	out := make([]Verdict, 0, len(evidence))
	for _, e := range evidence {
		out = append(out, Verdict{Path: e.Path, Decision: "retain", RemoteEvidence: []string{}, StateDigest: e.StateDigest, Source: SourceHost,
			Reason: "host evidence did not decide this candidate and the class prescribes no model publisher (judgment.publisher.adapter host)"})
	}
	return out
}
