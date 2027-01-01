package supervisor

import (
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"strings"
	"time"
)

// WithJudgment composes two hostctl-owned units through the incumbent adapter.
// No external publisher command or secret is installed in a supervisor artifact.
func WithJudgment(base Adapter, only bool) Adapter { return &judgmentAdapter{base, only} }

type judgmentAdapter struct {
	Adapter
	only bool
}

func judgmentSpec(s config.Supervisor) config.Supervisor {
	interval := 20
	s.Schedule = config.Schedule{IntervalMinutes: &interval}
	s.PreviousAuthority = config.PreviousAuthority{}
	s.Freshness = &config.Freshness{MaxAgeSeconds: 21600}
	s.WrapperArgv = nil
	return s
}
func (j *judgmentAdapter) parts(s config.Supervisor, p Paths) ([]Artifact, []Artifact, error) {
	var auto []Artifact
	var err error
	if !j.only {
		auto, err = j.Adapter.Derive(s, p)
		if err != nil {
			return nil, nil, err
		}
	}
	judge, err := j.Adapter.Derive(judgmentSpec(s), p)
	if err != nil {
		return nil, nil, err
	}
	judge = judgmentArtifacts(judge)
	return auto, judge, nil
}
func judgmentArtifacts(judge []Artifact) []Artifact {
	for i := range judge {
		a := &judge[i]
		a.Name = strings.ReplaceAll(a.Name, "storage-auto", "storage-judge")
		a.Path = strings.ReplaceAll(a.Path, "storage-auto", "storage-judge")
		a.Content = strings.ReplaceAll(a.Content, "storage-auto", "storage-judge")
		a.Content = strings.ReplaceAll(a.Content, "storage auto", "storage judge")
		a.Content = strings.ReplaceAll(a.Content, "<string>auto</string>", "<string>judge</string>")
		// Judge needs omp (usually ~/.bun/bin) and hostctl (~/.local/bin). Never embed API keys.
		home := ""
		if i := strings.Index(a.Content, "<key>WorkingDirectory</key><string>"); i >= 0 {
			rest := a.Content[i+len("<key>WorkingDirectory</key><string>"):]
			if j := strings.Index(rest, "</string>"); j >= 0 {
				home = rest[:j]
			}
		}
		if home != "" {
			from := "<key>PATH</key><string>/usr/bin:/bin:/usr/sbin:/sbin</string>"
			to := "<key>PATH</key><string>" + home + "/.bun/bin:" + home + "/.local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>"
			a.Content = strings.ReplaceAll(a.Content, from, to)
		}
		a.Content = strings.ReplaceAll(a.Content, "OnCalendar=*-*-* 00:00:00\n", "OnBootSec=60s\n")
		// An interval judge has no extra midnight calendar tick.
		a.Content = strings.ReplaceAll(a.Content, "<key>StartCalendarInterval</key><dict><key>Hour</key><integer>0</integer><key>Minute</key><integer>0</integer></dict>", "")
	}
	return judge
}
func (j *judgmentAdapter) Derive(s config.Supervisor, p Paths) ([]Artifact, error) {
	a, b, e := j.parts(s, p)
	return append(a, b...), e
}
func (j *judgmentAdapter) Observe(s config.Supervisor, p Paths, a []Artifact) State {
	return j.ObserveAt(s, p, a, time.Now())
}
func (j *judgmentAdapter) ObserveAt(s config.Supervisor, p Paths, a []Artifact, now time.Time) State {
	auto, judge, e := j.parts(s, p)
	if e != nil {
		return State{Evidence: e.Error()}
	}
	js := ObserveAt(j.Adapter, judgmentSpec(s), p, judge, now)
	// Judgment freshness is established by the documents in storage doctor, never
	// by storage auto's maintenance receipt.
	js.Run = neverInspectedRun(judgmentSpec(s), "", "judgment freshness is carried by judgment-v1 documents")
	js.Run.Command = "storage judge"
	if j.only {
		return js
	}
	st := ObserveAt(j.Adapter, s, p, auto, now)
	st.Available = st.Available && js.Available
	st.Installed = st.Installed && js.Installed
	st.Loaded = st.Loaded && js.Loaded
	st.Drift = append(st.Drift, js.Drift...)
	st.Evidence += "; judgment unit: " + js.Evidence
	return st
}

// ObserveJudgment isolates publisher enrollment from maintenance enrollment.
func (j *judgmentAdapter) ObserveJudgment(s config.Supervisor, p Paths, now time.Time) State {
	_, artifacts, err := j.parts(s, p)
	if err != nil {
		return State{Evidence: err.Error()}
	}
	return ObserveAt(j.Adapter, judgmentSpec(s), p, artifacts, now)
}

func (j *judgmentAdapter) Apply(op string, s config.Supervisor, p Paths, a []Artifact) error {
	_, err := j.ApplyReport(op, s, p, a)
	return err
}

// ApplyReport applies op to each composed unit in order and returns the
// outcomes of every unit that completed, including when a later unit fails.
func (j *judgmentAdapter) ApplyReport(op string, s config.Supervisor, p Paths, a []Artifact) ([]UnitOutcome, error) {
	auto, judge, err := j.parts(s, p)
	if err != nil {
		return nil, err
	}
	// All artifacts must match the same reviewed derivation before any mutation.
	expected := append(append([]Artifact{}, auto...), judge...)
	if !artifactsIdentityEqual(a, expected) {
		return nil, fmt.Errorf("judgment supervisor artifacts differ from derivation")
	}
	if op == "run" {
		if j.only {
			return nil, fmt.Errorf("no storage-auto unit is prescribed")
		}
		return ApplyReport(j.Adapter, op, s, p, auto)
	}
	outcomes := []UnitOutcome{}
	if !j.only {
		done, err := ApplyReport(j.Adapter, op, s, p, auto)
		outcomes = append(outcomes, done...)
		if err != nil {
			return outcomes, err
		}
	}
	judgeOp := op
	if op == "cutover" {
		judgeOp = "enable"
	}
	if op == "reverse" {
		judgeOp = "disable"
	}
	done, err := ApplyReport(j.Adapter, judgeOp, judgmentSpec(s), p, judge)
	return append(outcomes, done...), err
}
