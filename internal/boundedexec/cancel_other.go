//go:build !darwin && !linux

package boundedexec

import "os/exec"

func configureCancellation(cmd *exec.Cmd) {}
