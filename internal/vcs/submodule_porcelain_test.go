package vcs

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

var gitExecPath = sync.OnceValues(func() (string, error) {
	out, err := exec.Command(gittool.Path, "--exec-path").Output()
	return strings.TrimSpace(string(out)), err
})

// submodulePorcelain returns the command for `git submodule args...` run in
// dir with the file transport allowed, as a fixture needs for a local origin.
//
// It starts git's submodule script through sh instead of through git. git
// executes the installed script file itself, and on a macOS host every process
// started beneath a script launched that way was measured waiting about five
// seconds to begin: one `submodule add` of a local repository took 137 s,
// against 0.4 s for the same script started through sh, and a package that
// builds dozens of these fixtures ran past an hour. The script, its arguments
// and its environment are the ones git would have used, so the repository it
// leaves is the same. Only fixtures use this; hostctl never runs the script.
func submodulePorcelain(t *testing.T, dir string, args ...string) *exec.Cmd {
	t.Helper()
	execPath, err := gitExecPath()
	if err != nil {
		t.Fatalf("git --exec-path: %v", err)
	}
	cmd := exec.Command("/bin/sh", append([]string{filepath.Join(execPath, "git-submodule")}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"PATH="+execPath+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GIT_EXEC_PATH="+execPath,
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=protocol.file.allow", "GIT_CONFIG_VALUE_0=always",
	)
	return cmd
}
