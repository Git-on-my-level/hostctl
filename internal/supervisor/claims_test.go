package supervisor

import (
	"strings"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
)

func claimsUnits(t *testing.T, artifacts []Artifact) []Artifact {
	t.Helper()
	var out []Artifact
	for _, a := range artifacts {
		if strings.Contains(a.Name, "storage-claims") {
			out = append(out, a)
		}
	}
	return out
}

func TestClaimsPublisherUnitInvokesOnlyHostctlPublishClaims(t *testing.T) {
	paths := Paths{Home: "/home/operator", Binary: "/opt/bin/hostctl", Config: "/etc/host-config"}
	interval := 60
	spec := config.Supervisor{Schedule: config.Schedule{Hour: 4, Minute: 15, IntervalMinutes: &interval}, PreviousAuthority: config.PreviousAuthority{Unit: "old", Path: "/old"}}
	for _, base := range []Adapter{&launchd{}, &systemd{}} {
		for _, inner := range []Adapter{nil, base, WithJudgment(base, false)} {
			a := WithClaimsPublisher(inner, base, 2)
			artifacts, err := a.Derive(spec, paths)
			if err != nil {
				t.Fatal(err)
			}
			units := claimsUnits(t, artifacts)
			if len(units) == 0 {
				t.Fatalf("%s: no publisher unit", base.ID())
			}
			if inner == nil && len(units) != len(artifacts) {
				t.Fatalf("publisher-only derived other units: %+v", artifacts)
			}
			if inner != nil && len(artifacts) == len(units) {
				t.Fatal("composition dropped the maintenance unit")
			}
			for _, u := range units {
				c := u.Content
				if strings.Contains(c, "storage auto") || strings.Contains(c, "<string>auto</string>") || strings.Contains(c, "old") {
					t.Fatalf("publisher unit carries maintenance argv or incumbent: %s", c)
				}
				switch {
				case strings.HasSuffix(u.Name, ".plist") || base.ID() == "supervisor/launchd-user":
					if u.Name != "dev.hostctl.storage-claims" || !strings.HasSuffix(u.Path, "/Library/LaunchAgents/dev.hostctl.storage-claims.plist") {
						t.Fatalf("launchd identity: %s %s", u.Name, u.Path)
					}
					args, ok := launchdProgramArguments(c)
					if !ok || strings.Join(args, " ") != "/opt/bin/hostctl --config /etc/host-config storage publish-claims" {
						t.Fatalf("argv: %v", args)
					}
					if !strings.Contains(c, "<key>StartInterval</key><integer>120</integer>") || !strings.Contains(c, "<key>RunAtLoad</key><true/>") || strings.Contains(c, "StartCalendarInterval") {
						t.Fatalf("launchd schedule: %s", c)
					}
					if !strings.Contains(c, "storage-claims.log") {
						t.Fatalf("log path: %s", c)
					}
				case strings.HasSuffix(u.Name, ".service"):
					if !strings.Contains(c, `ExecStart="/opt/bin/hostctl" --config "/etc/host-config" storage publish-claims`) || !strings.Contains(c, "storage-claims.log") {
						t.Fatalf("service: %s", c)
					}
				case strings.HasSuffix(u.Name, ".timer"):
					if !strings.Contains(c, "OnUnitActiveSec=120s") || !strings.Contains(c, "OnBootSec=30s") || strings.Contains(c, "OnCalendar") || !strings.Contains(c, "Unit=hostctl-storage-claims.service") {
						t.Fatalf("timer: %s", c)
					}
				default:
					t.Fatalf("unexpected unit %s", u.Name)
				}
			}
			// The maintenance unit is byte-identical to the uncomposed derivation.
			if inner != nil {
				want, _ := inner.Derive(spec, paths)
				got := artifacts[:len(artifacts)-len(units)]
				if !artifactsIdentityEqual(got, want) {
					t.Fatal("composition changed the existing units")
				}
			}
		}
	}
}

func TestClaimsPublisherApplyRefusesArtifactsOutsideTheDerivation(t *testing.T) {
	paths := Paths{Home: "/home/operator", Binary: "/opt/bin/hostctl", Config: "/etc/host-config"}
	runner := &fakeRunner{}
	base := &launchd{runner}
	a := WithClaimsPublisher(nil, base, 1)
	artifacts, err := a.Derive(config.Supervisor{}, paths)
	if err != nil {
		t.Fatal(err)
	}
	tampered := append([]Artifact{}, artifacts...)
	tampered[0].Content = strings.Replace(tampered[0].Content, "publish-claims", "auto", 1)
	for _, op := range []string{"install", "enable", "disable", "remove"} {
		if err := a.Apply(op, config.Supervisor{}, paths, tampered); err == nil {
			t.Fatalf("%s accepted a tampered artifact", op)
		}
	}
	if len(runner.calls) != 0 {
		t.Fatalf("native supervisor was invoked: %v", runner.calls)
	}
	if err := a.Apply("run", config.Supervisor{}, paths, artifacts); err == nil || !strings.Contains(err.Error(), "no storage-auto unit") {
		t.Fatalf("publisher-only run: %v", err)
	}
}

// Plan and apply are a pair: a publisher-only prescription has nothing for
// `run` to start, so it gets no plan either. The other operations still plan.
func TestClaimsPublisherAlonePlansEverythingButRun(t *testing.T) {
	paths := Paths{Home: "/home/operator", Binary: "/opt/bin/hostctl", Config: "/etc/host-config"}
	publisherOnly := WithClaimsPublisher(nil, &launchd{&fakeRunner{}}, 1)
	if _, err := BuildPlan("run", publisherOnly, config.Supervisor{}, paths); err == nil || !strings.Contains(err.Error(), "no storage-auto unit") {
		t.Fatalf("publisher-only run was planned: %v", err)
	}
	for _, operation := range []string{"install", "enable", "disable", "remove"} {
		plan, err := BuildPlan(operation, publisherOnly, config.Supervisor{}, paths)
		if err != nil || len(plan.Artifacts) == 0 {
			t.Fatalf("%s: artifacts=%d err=%v", operation, len(plan.Artifacts), err)
		}
	}
}

func TestClaimsPublisherObservationReportsDocumentFreshnessElsewhere(t *testing.T) {
	paths := Paths{Home: t.TempDir(), Binary: "/opt/bin/hostctl", Config: "/etc/host-config"}
	base := &launchd{&fakeRunner{}}
	a := WithClaimsPublisher(WithJudgment(base, true), base, 1).(*claimsAdapter)
	st := a.ObserveClaimsPublisher(config.Supervisor{}, paths, time.Now())
	if st.Run.Command != ClaimsCommand || st.Run.Inspected || st.Installed {
		t.Fatalf("uninstalled publisher observed as: %+v", st)
	}
	if js := a.ObserveJudgment(config.Supervisor{}, paths, time.Now()); js.Run.Freshness.MaxAgeSeconds != 21600 {
		t.Fatalf("judgment observation hidden by composition: %+v", js.Run)
	}
}

func TestClaimsPublisherSystemDerivationRecognizedWithoutInventingInstallAuthority(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		spec, paths, owner := systemFixture("/home/operator", 501)
		base := NewSystem(goos, &fakeRunner{}, owner).(*systemAdapter)
		a := WithClaimsPublisher(nil, base, 1)
		artifacts, err := a.Derive(spec, paths)
		if err != nil {
			t.Fatal(err)
		}
		if matched, why := base.matchDerived(claimsSpec(spec, 1), paths, artifacts); !matched {
			t.Fatal(why)
		}
		for _, artifact := range artifacts {
			if strings.Contains(artifact.Content, "storage auto") || strings.Contains(artifact.Content, "<string>auto</string>") {
				t.Fatalf("system publisher runs maintenance: %s", artifact.Content)
			}
		}
		if err := a.Apply("install", spec, paths, artifacts); err != errAdminInstallUnavailable {
			t.Fatalf("invented administrative install: %v", err)
		}
	}
}
