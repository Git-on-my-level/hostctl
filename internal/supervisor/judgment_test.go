package supervisor

import (
	"github.com/Git-on-my-level/hostctl/internal/config"
	"strings"
	"testing"
)

func TestJudgmentUnitsInvokeOnlyHostctl(t *testing.T) {
	for _, base := range []Adapter{&launchd{}, &systemd{}} {
		for _, only := range []bool{false, true} {
			a := WithJudgment(base, only)
			artifacts, err := a.Derive(config.Supervisor{}, Paths{Home: "/home/operator", Binary: "/opt/bin/hostctl", Config: "/etc/host-config"})
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, artifact := range artifacts {
				if strings.Contains(artifact.Name, "storage-judge") {
					found = true
					if strings.Contains(artifact.Content, "omp") || strings.Contains(artifact.Content, "ZAI_API_KEY") {
						t.Fatalf("publisher leaked into unit: %+v", artifact)
					}
					if strings.Contains(artifact.Content, "<key>PATH</key>") && (!strings.Contains(artifact.Content, "/.bun/bin:") || !strings.Contains(artifact.Content, "/.local/bin:")) {
						t.Fatalf("judge PATH missing omp locations: %s", artifact.Content)
					}
					if strings.HasSuffix(artifact.Name, ".timer") {
						if !strings.Contains(artifact.Content, "1200s") {
							t.Fatal("no interval")
						}
					} else if !strings.Contains(artifact.Content, "storage judge") && !strings.Contains(artifact.Content, "<string>storage</string><string>judge</string>") {
						t.Fatal("unit does not invoke judge")
					}
				} else if only {
					t.Fatal("judge-only derived unrelated maintenance")
				}
			}
			if !found {
				t.Fatal("no judge")
			}
		}
	}
}

func TestJudgmentSystemDerivationRecognizedWithoutInventingInstallAuthority(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		spec, paths, owner := systemFixture("/home/operator", 501)
		base := NewSystem(goos, &fakeRunner{}, owner).(*systemAdapter)
		a := WithJudgment(base, true)
		artifacts, err := a.Derive(spec, paths)
		if err != nil {
			t.Fatal(err)
		}
		if matched, why := base.matchDerived(judgmentSpec(spec), paths, artifacts); !matched {
			t.Fatal(why)
		}
		if err := a.Apply("install", spec, paths, artifacts); err != errAdminInstallUnavailable {
			t.Fatalf("invented administrative install: %v", err)
		}
	}
}
