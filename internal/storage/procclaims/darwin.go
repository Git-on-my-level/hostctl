//go:build darwin

package procclaims

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/unix"

	"hostctl/internal/boundedfs"
)

const (
	systemProcess  = 0x200  // P_SYSTEM in sys/proc.h
	exitingProcess = 0x2000 // P_WEXIT in sys/proc.h
	zombieProcess  = 5      // SZOMB in sys/proc.h
)

// argv and environment visibility on Darwin is user-scoped. Inspect own-user
// processes and keep lsof as the separate open-handle authority across users.
// An empty target checks metadata visibility without resolving build paths.
func ScanDarwin(ctx context.Context, target string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if target != "" {
		if !filepath.IsAbs(target) {
			return false, errors.New("process-claim target is not absolute")
		}
		target = filepath.Clean(target)
	}
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return false, err
	}
	if len(procs) > boundedfs.MaxEntries {
		return false, errors.New("process list exceeds the read limit")
	}
	uid := uint32(os.Geteuid())
	for _, proc := range procs {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		pid := int(proc.Proc.P_pid)
		if pid <= 0 || proc.Proc.P_flag&(systemProcess|exitingProcess) != 0 || proc.Proc.P_stat == zombieProcess {
			continue
		}
		if uid != 0 && proc.Eproc.Ucred.Uid != uid {
			tool := buildTool(unix.ByteSliceToString(proc.Proc.P_comm[:]))
			if pathOptions[tool] != nil || cargoTool(tool) {
				return false, metadataError(pid, errors.New("known build process belongs to another effective user"))
			}
			continue
		}
		claimed, err := darwinProcessClaim(ctx, proc, target)
		if err != nil {
			return false, metadataError(pid, err)
		}
		if claimed {
			return true, nil
		}
	}
	return false, ctx.Err()
}

func darwinProcessClaim(ctx context.Context, proc unix.KinfoProc, target string) (bool, error) {
	pid := int(proc.Proc.P_pid)
	var err error
	for range 2 {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		var cwd string
		cwd, err = darwinCwd(pid)
		if errors.Is(err, unix.ESRCH) {
			// proc_pidinfo no longer resolves this PID to a live process.
			return false, nil
		}
		if err == nil {
			if contains(target, cwd) {
				return true, nil
			}
			var p process
			p, err = darwinArgs(pid)
			if err == nil {
				p.cwd = cwd
				return p.claims(target)
			}
		}
		// kern.procargs2 can return EINVAL or EIO across exec/exit. Verify
		// liveness or retry metadata; a persistent failure still refuses.
		live, probeErr := unix.SysctlKinfoProcSlice("kern.proc.pid", pid)
		if probeErr == nil && (len(live) == 0 || live[0].Proc.P_flag&exitingProcess != 0 ||
			live[0].Proc.P_stat == zombieProcess || live[0].Proc.P_starttime != proc.Proc.P_starttime) {
			return false, nil
		}
	}
	return false, err
}

func darwinCwd(pid int) (string, error) {
	// proc_pidinfo(PROC_PIDVNODEPATHINFO), the LP64 proc_vnodepathinfo ABI
	// in <sys/proc_info.h>. The first vnode path starts after its stat data.
	const (
		callPIDInfo       = 2
		pidVnodePathInfo  = 9
		vnodePathInfoSize = 2352
		cwdPathOffset     = 152
		maxPathLen        = 1024
	)
	var info [vnodePathInfoSize]byte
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

func darwinArgs(pid int) (process, error) {
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return process{}, err
	}
	return parseDarwinArgs(data)
}

func parseDarwinArgs(data []byte) (process, error) {
	if len(data) < 4 {
		return process{}, errors.New("process argument count is missing")
	}
	count := int(binary.NativeEndian.Uint32(data[:4]))
	_, rest, ok := bytes.Cut(data[4:], []byte{0})
	if !ok || count == 0 || count > len(rest) {
		return process{}, errors.New("process arguments are incomplete")
	}
	rest = bytes.TrimLeft(rest, "\x00") // padding after the executable path
	var p process
	for range count {
		var arg []byte
		arg, rest, ok = bytes.Cut(rest, []byte{0})
		if !ok {
			return process{}, errors.New("process argument list is truncated")
		}
		p.argv = append(p.argv, string(arg))
	}
	env, err := cargoEnv(rest)
	p.env = env
	p.envRedacted = len(bytes.Trim(rest, "\x00")) == 0
	return p, err
}
