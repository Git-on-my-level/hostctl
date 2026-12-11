package secrets

import (
	"fmt"

	secretconfig "github.com/Git-on-my-level/hostctl/internal/secrets/config"
)

// NativeRoute contains selectors, never a credential value or a shell program.
// Consumers execute argv directly outside model context. Native reads are not
// mediated or access-journaled by hostctl; this is discovery, not a secret broker.
type NativeRoute struct {
	Kind                     string   `json:"kind"`
	Path                     string   `json:"path,omitempty"`
	Argv                     []string `json:"argv,omitempty"`
	OutputContainsSecret     bool     `json:"output_contains_secret"`
	AccessJournaledByHostctl bool     `json:"access_journaled_by_hostctl"`
}

func ConsumptionRoute(ref secretconfig.Reference) (NativeRoute, error) {
	r := NativeRoute{OutputContainsSecret: true}
	switch ref.Backing {
	case "file":
		r.Kind = "read_file_bytes"
		r.Path = ref.Item.Path
	case "hardware_sealed":
		r.Kind = "exec_argv"
		r.Argv = []string{"systemd-creds", "decrypt", "--name=" + ref.Name, ref.Item.Path, "-"}
	case "os_keychain":
		r.Kind = "exec_argv"
		r.Argv = []string{"/usr/bin/security", "find-generic-password", "-a", ref.Item.Account, "-s", ref.Item.Service, "-w"}
	default:
		return NativeRoute{}, fmt.Errorf("unsupported credential backing")
	}
	return r, nil
}
