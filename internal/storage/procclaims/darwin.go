//go:build darwin

package procclaims

import (
	"bytes"
	"context"
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	systemProcess  = 0x200  // P_SYSTEM in sys/proc.h
	exitingProcess = 0x2000 // P_WEXIT in sys/proc.h
	zombieProcess  = 5      // SZOMB in sys/proc.h
)

// ScanDarwin scans the live kernel process table. argv and environment
// visibility on Darwin is user-scoped: own-user processes are inspected and
// lsof stays the separate open-handle authority across users. An empty target
// verifies the mechanism without judging any other process.
func ScanDarwin(ctx context.Context, target string) (bool, error) {
	return Scanner{Table: LiveDarwinTable{}}.Scan(ctx, target)
}

// LiveDarwinTable reads the kernel's process table through sysctl and
// proc_pidinfo.
type LiveDarwinTable struct{}

func darwinProcess(proc unix.KinfoProc) Process {
	start := proc.Proc.P_starttime
	return Process{
		PID:     int(proc.Proc.P_pid),
		UID:     proc.Eproc.Ucred.Uid,
		Start:   start.Sec*1_000_000 + int64(start.Usec),
		Command: unix.ByteSliceToString(proc.Proc.P_comm[:]),
		System:  proc.Proc.P_flag&systemProcess != 0,
		Exiting: proc.Proc.P_flag&exitingProcess != 0,
		Zombie:  proc.Proc.P_stat == zombieProcess,
	}
}

func (LiveDarwinTable) List() ([]Process, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	out := make([]Process, 0, len(procs))
	for _, proc := range procs {
		out = append(out, darwinProcess(proc))
	}
	return out, nil
}

// Lookup answers found=false only when kern.proc.pid returns no record, which
// is the kernel saying no process has this PID.
func (LiveDarwinTable) Lookup(pid int) (Process, bool, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.pid", pid)
	if err != nil {
		return Process{}, false, err
	}
	if len(procs) == 0 {
		return Process{}, false, nil
	}
	if int(procs[0].Proc.P_pid) != pid {
		return Process{}, false, errors.New("process lookup returned a different PID")
	}
	return darwinProcess(procs[0]), true, nil
}

func (LiveDarwinTable) EffectiveUID() uint32 { return uint32(os.Geteuid()) }
func (LiveDarwinTable) Self() int            { return os.Getpid() }

// Cwd reads proc_pidinfo(PROC_PIDVNODEPATHINFO), the LP64 proc_vnodepathinfo
// ABI in <sys/proc_info.h>. The first vnode path starts after its stat data.
func (LiveDarwinTable) Cwd(pid int) (string, error) {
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

// Args reads kern.procargs2. Across exec and exit the kernel answers EIO or
// EINVAL for a process that still has a record; the scan verifies liveness
// before it skips one.
func (LiveDarwinTable) Args(pid int) ([]byte, error) {
	return unix.SysctlRaw("kern.procargs2", pid)
}
