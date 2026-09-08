package app

import "testing"

func TestSystemOwnerSourcePathsIgnoreAdministratorEnvironment(t *testing.T) {
	t.Setenv("HOME", "/root")
	t.Setenv("XDG_DATA_HOME", "/administrator-data")
	for _, tc := range []struct{ goos, home, want string }{
		{"darwin", "/Users/worker", "/Users/worker/Library/Application Support/hostctl/config-source"},
		{"linux", "/srv/worker", "/srv/worker/.local/share/hostctl/config-source"},
	} {
		p, err := systemOwnerSourcePaths(tc.goos, tc.home)
		if err != nil || p.Base != tc.want || p.Checkout != tc.want+"/checkout" || p.State != tc.want+"/state.json" {
			t.Fatalf("paths=%+v err=%v", p, err)
		}
	}
	for _, tc := range []struct{ goos, home string }{{"unknown", "/srv/worker"}, {"linux", "/"}, {"linux", "relative"}, {"darwin", "/Users/worker/../root"}} {
		if _, err := systemOwnerSourcePaths(tc.goos, tc.home); err == nil {
			t.Fatalf("accepted unsupported paths %+v", tc)
		}
	}
}
