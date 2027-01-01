package supervisor

import (
	"fmt"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

// ClaimsCommand is the hostctl subcommand the derived claims unit runs.
const ClaimsCommand = "storage publish-claims"

// WithClaimsPublisher composes the built-in claims publisher's unit after the
// hostctl-owned units inner derives. raw is the scope's plain adapter, which
// derives the publisher unit exactly as it derives storage-auto and is then
// renamed, as the judgment unit is. inner is nil when the publisher is the
// only prescribed unit. Nothing outside hostctl is named or installed.
func WithClaimsPublisher(inner, raw Adapter, refreshMinutes int) Adapter {
	return &claimsAdapter{inner: inner, raw: raw, refresh: refreshMinutes}
}

type claimsAdapter struct {
	inner   Adapter
	raw     Adapter
	refresh int
}

func claimsSpec(s config.Supervisor, refreshMinutes int) config.Supervisor {
	interval := refreshMinutes
	s.Schedule = config.Schedule{IntervalMinutes: &interval}
	s.PreviousAuthority = config.PreviousAuthority{}
	// Publisher freshness is the claims document's own TTL, read by doctor.
	s.Freshness = nil
	s.WrapperArgv = nil
	return s
}

// claimsArtifacts turns a storage-auto derivation into the publisher unit:
// a different label and log, the publish-claims argv, no daily calendar tick,
// and an immediate first run so a fresh document exists right after load.
func claimsArtifacts(units []Artifact) []Artifact {
	out := make([]Artifact, len(units))
	for i, a := range units {
		a.Name = strings.ReplaceAll(a.Name, "storage-auto", "storage-claims")
		a.Path = strings.ReplaceAll(a.Path, "storage-auto", "storage-claims")
		c := strings.ReplaceAll(a.Content, "storage-auto", "storage-claims")
		c = strings.ReplaceAll(c, "storage auto", ClaimsCommand)
		c = strings.ReplaceAll(c, "<string>storage</string><string>auto</string>", "<string>storage</string><string>publish-claims</string>")
		c = strings.ReplaceAll(c, "Description=hostctl storage scheduled one-shot", "Description=hostctl built-in claims publisher")
		c = strings.ReplaceAll(c, "Description=hostctl storage schedule\n", "Description=hostctl claims publisher schedule\n")
		c = strings.ReplaceAll(c, "<key>StartCalendarInterval</key><dict><key>Hour</key><integer>0</integer><key>Minute</key><integer>0</integer></dict>\n", "")
		c = strings.Replace(c, "<key>WorkingDirectory</key>", "<key>RunAtLoad</key><true/>\n<key>WorkingDirectory</key>", 1)
		c = strings.ReplaceAll(c, "OnCalendar=*-*-* 00:00:00\n", "OnBootSec=30s\nOnActiveSec=10s\n")
		a.Content = c
		out[i] = a
	}
	return out
}

func (c *claimsAdapter) ID() string { return c.raw.ID() }

func (c *claimsAdapter) parts(s config.Supervisor, p Paths) ([]Artifact, []Artifact, error) {
	var others []Artifact
	if c.inner != nil {
		var err error
		if others, err = c.inner.Derive(s, p); err != nil {
			return nil, nil, err
		}
	}
	units, err := c.raw.Derive(claimsSpec(s, c.refresh), p)
	if err != nil {
		return nil, nil, err
	}
	return others, claimsArtifacts(units), nil
}

func (c *claimsAdapter) Derive(s config.Supervisor, p Paths) ([]Artifact, error) {
	others, claims, err := c.parts(s, p)
	return append(others, claims...), err
}

func (c *claimsAdapter) Observe(s config.Supervisor, p Paths, a []Artifact) State {
	return c.ObserveAt(s, p, a, time.Now())
}

func (c *claimsAdapter) observeClaims(s config.Supervisor, p Paths, claims []Artifact, now time.Time) State {
	spec := claimsSpec(s, c.refresh)
	st := ObserveAt(c.raw, spec, p, claims, now)
	st.Run = neverInspectedRun(spec, "", "claims publisher freshness is carried by its claims-v1 document; storage doctor reads it")
	st.Run.Command = ClaimsCommand
	st.Run.Unit = executionUnit(claims)
	return st
}

func (c *claimsAdapter) ObserveAt(s config.Supervisor, p Paths, a []Artifact, now time.Time) State {
	others, claims, err := c.parts(s, p)
	if err != nil {
		return State{Drift: []Drift{}, Evidence: err.Error()}
	}
	cs := c.observeClaims(s, p, claims, now)
	if c.inner == nil {
		return cs
	}
	st := ObserveAt(c.inner, s, p, others, now)
	st.Available = st.Available && cs.Available
	st.Installed = st.Installed && cs.Installed
	st.Loaded = st.Loaded && cs.Loaded
	st.Drift = append(st.Drift, cs.Drift...)
	st.Evidence += "; claims publisher unit: " + cs.Evidence
	return st
}

// ObserveClaimsPublisher isolates the publisher unit's enrollment.
func (c *claimsAdapter) ObserveClaimsPublisher(s config.Supervisor, p Paths, now time.Time) State {
	_, claims, err := c.parts(s, p)
	if err != nil {
		return State{Drift: []Drift{}, Evidence: err.Error()}
	}
	return c.observeClaims(s, p, claims, now)
}

// ObserveJudgment forwards to a composed judgment adapter, so composing the
// publisher never hides the judgment unit from doctor.
func (c *claimsAdapter) ObserveJudgment(s config.Supervisor, p Paths, now time.Time) State {
	if judge, ok := c.inner.(interface {
		ObserveJudgment(config.Supervisor, Paths, time.Time) State
	}); ok {
		return judge.ObserveJudgment(s, p, now)
	}
	return State{Drift: []Drift{}, Evidence: "no judgment unit is composed"}
}

func (c *claimsAdapter) Apply(op string, s config.Supervisor, p Paths, a []Artifact) error {
	_, err := c.ApplyReport(op, s, p, a)
	return err
}

// ApplyReport applies op to the composed units, then the publisher unit, and
// returns every completed unit's outcome even when a later unit fails.
func (c *claimsAdapter) ApplyReport(op string, s config.Supervisor, p Paths, a []Artifact) ([]UnitOutcome, error) {
	others, claims, err := c.parts(s, p)
	if err != nil {
		return nil, err
	}
	// Every artifact must match the reviewed derivation before any mutation.
	if !artifactsIdentityEqual(a, append(append([]Artifact{}, others...), claims...)) {
		return nil, fmt.Errorf("claims publisher supervisor artifacts differ from derivation")
	}
	if op == "run" {
		if c.inner == nil {
			return nil, fmt.Errorf("no storage-auto unit is prescribed")
		}
		return ApplyReport(c.inner, op, s, p, others)
	}
	outcomes := []UnitOutcome{}
	if c.inner != nil {
		done, err := ApplyReport(c.inner, op, s, p, others)
		outcomes = append(outcomes, done...)
		if err != nil {
			return outcomes, err
		}
	}
	claimsOp := op
	switch op {
	case "cutover":
		claimsOp = "enable"
	case "reverse":
		claimsOp = "disable"
	}
	done, err := ApplyReport(c.raw, claimsOp, claimsSpec(s, c.refresh), p, claims)
	return append(outcomes, done...), err
}
