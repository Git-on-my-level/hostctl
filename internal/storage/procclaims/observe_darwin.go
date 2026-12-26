//go:build darwin

package procclaims

import (
	"bytes"
	"context"
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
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
		p, live, err := darwinInspect(ctx, proc, uid)
		if errors.Is(err, errOtherUser) {
			obs.NotVisible++
			continue
		}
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
func darwinInspect(ctx context.Context, proc unix.KinfoProc, uid uint32) (process, bool, error) {
	pid := int(proc.Proc.P_pid)
	var err error
	for range 2 {
		if err := ctx.Err(); err != nil {
			return process{}, false, err
		}
		var cwd string
		cwd, err = observeDarwinCwd(pid)
		if errors.Is(err, unix.ESRCH) {
			return process{}, false, nil
		}
		if err == nil {
			var p process
			var raw []byte
			if raw, err = unix.SysctlRaw("kern.procargs2", pid); err == nil {
				p, err = parseDarwinArgs(raw)
			}
			if err == nil {
				p.cwd = cwd
				return p, true, nil
			}
		}
		live, probeErr := unix.SysctlKinfoProcSlice("kern.proc.pid", pid)
		if probeErr == nil {
			if len(live) == 0 {
				return process{}, false, nil
			}
			if int(live[0].Proc.P_pid) != pid {
				continue
			}
			if live[0].Proc.P_flag&exitingProcess != 0 || live[0].Proc.P_stat == zombieProcess || live[0].Proc.P_starttime != proc.Proc.P_starttime {
				return process{}, false, nil
			}
			if live[0].Proc.P_flag&systemProcess != 0 || (uid != 0 && live[0].Eproc.Ucred.Uid != uid) {
				return process{}, false, errOtherUser
			}
		}
	}
	return process{}, false, err
}

// observeDarwinCwd reads proc_pidinfo(PROC_PIDVNODEPATHINFO), the LP64
// proc_vnodepathinfo ABI in <sys/proc_info.h>. It is kept local to the
// observer so the apply-time scan's own reader can change independently.
func observeDarwinCwd(pid int) (string, error) {
	const (
		callPIDInfo       = 2
		pidVnodePathInfo  = 9
		vnodePathInfoSize = 2352
		cwdPathOffset     = 152
		maxPathLen        = 1024
	)
	var info [vnodePathInfoSize]byte
	//lint:ignore SA1019 x/sys/unix exports no proc_pidinfo wrapper on Darwin
	n, _, errno := unix.Syscall6(unix.SYS_PROC_INFO, callPIDInfo, uintptr(pid), pidVnodePathInfo, 0, uintptr(unsafe.Pointer(&info[0])), uintptr(len(info)))
	if errno != 0 {
		return "", errno
	}
	if n != uintptr(len(info)) {
		return "", errors.New("process vnode record has an unexpected size")
	}
	cwd, _, ok := bytes.Cut(info[cwdPathOffset:cwdPathOffset+maxPathLen], []byte{0})
	if !ok || len(cwd) == 0 || cwd[0] != '/' {
		return "", errors.New("process working directory is incomplete")
	}
	return string(cwd), nil
}
