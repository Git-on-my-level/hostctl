//go:build darwin

package procclaims

import (
	"context"
	"errors"
	"os"

	"golang.org/x/sys/unix"

	"hostctl/internal/boundedfs"
)

// Observe reads every process this user may inspect. On Darwin argv and the
// working directory of another effective user's process are not readable
// without privilege, so those are counted as not visible; root sees all.
func Observe(ctx context.Context) (Observation, error) {
	obs := Observation{Processes: []Observed{}}
	if err := ctx.Err(); err != nil {
		return obs, err
	}
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return obs, err
	}
	if len(procs) == 0 {
		return obs, errors.New("process table read returned no processes")
	}
	if len(procs) > boundedfs.MaxEntries {
		return obs, errors.New("process list exceeds the read limit")
	}
	uid := uint32(os.Geteuid())
	for _, proc := range procs {
		if err := ctx.Err(); err != nil {
			return obs, err
		}
		pid := int(proc.Proc.P_pid)
		if pid <= 0 {
			continue
		}
		obs.Listed++
		if proc.Proc.P_flag&exitingProcess != 0 || proc.Proc.P_stat == zombieProcess {
			obs.Exited++
			continue
		}
		if proc.Proc.P_flag&systemProcess != 0 || (uid != 0 && proc.Eproc.Ucred.Uid != uid) {
			obs.NotVisible++
			continue
		}
		p, live, err := darwinInspect(ctx, proc)
		if err != nil {
			return obs, metadataError(pid, err)
		}
		if !live {
			obs.Exited++
			continue
		}
		paths, err := p.observedPaths()
		if err != nil {
			return obs, metadataError(pid, err)
		}
		obs.Inspected++
		obs.Processes = append(obs.Processes, Observed{PID: pid, Paths: paths})
	}
	return obs, ctx.Err()
}

// darwinInspect reads one process's cwd and argv, retrying once across the
// exec/exit transitions where kern.procargs2 briefly fails. It reports a
// process that is verifiably gone as not live; any other failure is an error.
func darwinInspect(ctx context.Context, proc unix.KinfoProc) (process, bool, error) {
	pid := int(proc.Proc.P_pid)
	var err error
	for range 2 {
		if err := ctx.Err(); err != nil {
			return process{}, false, err
		}
		var cwd string
		cwd, err = darwinCwd(pid)
		if errors.Is(err, unix.ESRCH) {
			return process{}, false, nil
		}
		if err == nil {
			var p process
			p, err = darwinArgs(pid)
			if err == nil {
				p.cwd = cwd
				return p, true, nil
			}
		}
		live, probeErr := unix.SysctlKinfoProcSlice("kern.proc.pid", pid)
		if probeErr == nil && (len(live) == 0 || live[0].Proc.P_flag&exitingProcess != 0 ||
			live[0].Proc.P_stat == zombieProcess || live[0].Proc.P_starttime != proc.Proc.P_starttime) {
			return process{}, false, nil
		}
	}
	return process{}, false, err
}
