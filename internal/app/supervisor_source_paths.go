package app

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Git-on-my-level/hostctl/internal/configsource"
)

// systemOwnerSourcePaths resolves the standard enrollment location of a system
// job's account. Unlike DefaultPaths it must not inherit an administrator's HOME
// or XDG_DATA_HOME. Callers must verify the selected prescription belongs to this
// enrollment before enabling a system config-source job.
func systemOwnerSourcePaths(goos, home string) (configsource.Paths, error) {
	if !filepath.IsAbs(home) || filepath.Clean(home) != home || home == "/" || strings.ContainsAny(home, "\x00\r\n") {
		return configsource.Paths{}, fmt.Errorf("system supervisor requires a clean absolute owner home")
	}
	var data string
	switch goos {
	case "darwin":
		data = filepath.Join(home, "Library", "Application Support")
	case "linux":
		data = filepath.Join(home, ".local", "share")
	default:
		return configsource.Paths{}, fmt.Errorf("system config-source paths unavailable for %s", goos)
	}
	base := filepath.Join(data, "hostctl", "config-source")
	return configsource.Paths{Base: base, Checkout: filepath.Join(base, "checkout"), State: filepath.Join(base, "state.json")}, nil
}
