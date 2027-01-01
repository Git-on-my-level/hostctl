package procclaims

import (
	"bytes"
	"errors"
	"io/fs"
	"strconv"
	"syscall"
)

// ErrNoArguments reports a process whose argument list read back empty. A
// kernel thread never has one; any other process that reads this way is
// exiting or hiding it, and is not verified.
var ErrNoArguments = errors.New("process argument list is empty")

// pfKthread is the kernel's PF_KTHREAD task flag. Only the kernel sets it, and
// it is cleared before a task can run a user program.
const pfKthread = 0x00200000

// KernelThread reports whether a /proc/<pid>/stat record positively identifies
// a kernel thread, by the kernel's own task flag rather than by its name,
// parent, or empty metadata, all of which a user process can imitate. A kernel
// thread has no user memory, so it has no arguments, environment, or mappings
// to read: an empty argv and an environ that fails with ESRCH are its complete
// answer. A missing, short, or malformed record is not a kernel thread.
func KernelThread(stat []byte) bool {
	// The command name in parentheses may itself contain spaces and
	// parentheses. After it: state ppid pgrp session tty_nr tpgid flags.
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return false
	}
	fields := bytes.Fields(stat[end+1:])
	if len(fields) < 7 || len(fields[0]) != 1 {
		return false
	}
	flags, err := strconv.ParseUint(string(fields[6]), 10, 32)
	return err == nil && flags&pfKthread != 0
}

// processAbsent is true when a procfs read failed the way a vanished process
// fails: ENOENT once its entry is removed, ESRCH while it is torn down. A live
// kernel thread's environ also answers ESRCH on newer kernels, so this alone
// never proves an exit.
func processAbsent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}
