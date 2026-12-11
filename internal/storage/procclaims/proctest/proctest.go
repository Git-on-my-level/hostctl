// Package proctest supplies fixed process tables for tests whose subject is
// not the live process table. The claim scan runs unchanged over them; only
// its source is deterministic. Production code never imports this package.
package proctest

import (
	"encoding/binary"
	"errors"
	"syscall"

	"github.com/Git-on-my-level/hostctl/internal/storage/procclaims"
)

// Entry is one process in a fixed table.
type Entry struct {
	Process procclaims.Process
	Cwd     string
	Argv    []string
	Env     []string
	// CwdErr and ArgsErr, when set, are returned instead of metadata.
	CwdErr  error
	ArgsErr error
}

// Table is a fixed process table. Lookup answers from the same entries, so a
// process stays the same lifetime for the whole test.
type Table struct {
	Entries []Entry
	UID     uint32
	SelfPID int
}

const (
	quietUID = 501
	quietPID = 4242
)

// Quiet is a closed world holding only the scanning process, whose working
// directory is the filesystem root and whose arguments name no build path.
// Nothing in it claims any candidate below the root.
func Quiet() *Table {
	return &Table{UID: quietUID, SelfPID: quietPID, Entries: []Entry{{
		Process: procclaims.Process{PID: quietPID, UID: quietUID, Start: 1, Command: "hostctl.test"},
		Cwd:     "/",
		Argv:    []string{"hostctl.test"},
	}}}
}

func (t *Table) find(pid int) (Entry, bool) {
	for _, entry := range t.Entries {
		if entry.Process.PID == pid {
			return entry, true
		}
	}
	return Entry{}, false
}

func (t *Table) List() ([]procclaims.Process, error) {
	out := make([]procclaims.Process, 0, len(t.Entries))
	for _, entry := range t.Entries {
		out = append(out, entry.Process)
	}
	return out, nil
}

func (t *Table) Lookup(pid int) (procclaims.Process, bool, error) {
	entry, ok := t.find(pid)
	return entry.Process, ok, nil
}

func (t *Table) Cwd(pid int) (string, error) {
	entry, ok := t.find(pid)
	if !ok {
		return "", syscall.ESRCH
	}
	if entry.CwdErr != nil {
		return "", entry.CwdErr
	}
	return entry.Cwd, nil
}

func (t *Table) Args(pid int) ([]byte, error) {
	entry, ok := t.find(pid)
	if !ok {
		return nil, syscall.EINVAL
	}
	if entry.ArgsErr != nil {
		return nil, entry.ArgsErr
	}
	if len(entry.Argv) == 0 {
		return nil, errors.New("fixed process has no arguments")
	}
	return ProcArgs(entry.Argv, entry.Env), nil
}

func (t *Table) EffectiveUID() uint32 { return t.UID }
func (t *Table) Self() int            { return t.SelfPID }

// ProcArgs encodes argv and env in the KERN_PROCARGS2 layout: a native-endian
// argc, the executable path, padding, then NUL-terminated argv and env.
func ProcArgs(argv, env []string) []byte {
	data := binary.NativeEndian.AppendUint32(nil, uint32(len(argv)))
	data = append(data, argv[0]...)
	data = append(data, 0, 0, 0)
	for _, value := range append(append([]string(nil), argv...), env...) {
		data = append(data, value...)
		data = append(data, 0)
	}
	return data
}
