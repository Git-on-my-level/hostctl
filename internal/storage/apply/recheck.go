package apply

import (
	"fmt"
	"io/fs"
	"strconv"

	storageplan "github.com/Git-on-my-level/hostctl/internal/storage/plan"
)

// Result is the per-action outcome vocabulary of SPEC section 6. Every planned
// action ends in exactly one of these, and the run is partial unless every
// action is Applied or AlreadyAbsent.
type Result string

const (
	// Applied: the destructive syscall ran and reported success.
	ResultApplied Result = "applied"
	// AlreadyAbsent: the exact target was already gone. Idempotency, not error.
	ResultAlreadyAbsent Result = "already_absent"
	// SkippedGate: a gate failed at re-check. Never escalated into a deletion.
	ResultSkippedGate Result = "skipped_gate"
	// SkippedInUse: a fresh positive activity/claim probe retained the path.
	ResultSkippedInUse Result = "skipped_in_use"
	// Uncertain: the journal says the syscall was started but recorded no
	// outcome. Never assumed applied.
	ResultUncertain Result = "uncertain"
	// Failed: the syscall ran and reported failure.
	ResultFailed Result = "failed"
)

// Decision is what the re-check permits for one action right now. It is
// deliberately not a Result: only AllowAct can become "applied" or "failed", and
// that depends on a syscall this package never makes.
type Decision string

const (
	// DecisionAct: the observed object is the exact planned target. The caller
	// may perform the destructive syscall on this exact path.
	DecisionAct Decision = "act"
	// DecisionAlreadyAbsent: nothing exists at the path. The action's intent is
	// already satisfied.
	DecisionAlreadyAbsent Decision = "already_absent"
	// DecisionSkipGate: something exists at the path, but it is not the planned
	// target. This is the substitution case, and it is never a deletion.
	DecisionSkipGate Decision = "skip_gate"
)

// Result maps a decision onto the outcome it produces when the caller does not
// go on to make a syscall. DecisionAct has no outcome yet, so it maps to
// ResultUncertain: a caller that records an outcome for an action it decided to
// act on, without acting, must call it uncertain rather than applied.
func (d Decision) Result() Result {
	switch d {
	case DecisionAlreadyAbsent:
		return ResultAlreadyAbsent
	case DecisionSkipGate:
		return ResultSkippedGate
	default:
		return ResultUncertain
	}
}

// Observed is what lstat says about the exact planned path, right now.
//
// It is a value rather than a syscall so the decision is pure and exhaustively
// testable: the substitution cases that matter (an inode replaced between plan
// and apply, a symlink swapped in for a file, a mount moved underneath) are
// impossible to provoke reliably against a live filesystem and trivial to
// enumerate here.
//
// Exists false means lstat reported ENOENT. Any other lstat error is NOT an
// absent target: the caller must treat it as indeterminate and skip the action
// without calling Recheck, because "I could not look" is not "it is not there".
type Observed struct {
	Exists bool
	// Device and Inode are the decimal string forms used throughout the plan
	// schema, so they compare with plan values without reformatting.
	Device string
	Inode  string
	// Mode is uint32(fs.FileMode) as recorded at plan time: permission bits and
	// Go's type bits together. Compare with ObservedFromFileInfo to build it.
	Mode uint32
}

// ObservedFromFileInfo builds an Observed from an lstat result and the device
// and inode the caller read out of the platform stat structure. Keeping the
// syscall in the caller keeps this package free of build tags and of any code
// path that touches a host.
func ObservedFromFileInfo(info fs.FileInfo, device, inode uint64) Observed {
	return Observed{
		Exists: true,
		Device: strconv.FormatUint(device, 10),
		Inode:  strconv.FormatUint(inode, 10),
		Mode:   uint32(info.Mode()),
	}
}

// Recheck classifies one planned action against a fresh observation of its exact
// path, immediately before the caller would act on it. It returns the decision
// and a human-readable reason; the reason is always populated, including for
// DecisionAct, so the journal can record why acting was permitted.
//
// The rules are SPEC section 6's, in order of how dangerous getting them wrong
// would be:
//
//   - Nothing there: already_absent. The exact target being gone is the intent,
//     not an error.
//   - Something there that is not the planned inode on the planned device:
//     skipped_gate. A path is not an identity. Between plan and apply the path
//     may have been recreated, replaced by a symlink, or moved to another
//     filesystem, and each of those is a different object wearing the same name.
//   - Type or permission bits changed: skipped_gate. The object may share the
//     inode number and still not be what was reviewed, and a directory that
//     became a file (or the reverse) would take a different syscall entirely.
//
// It never returns a deletion decision for anything but an exact match, and it
// makes no syscall of its own.
func Recheck(action storageplan.Action, observed Observed) (Decision, string) {
	if !observed.Exists {
		return DecisionAlreadyAbsent, fmt.Sprintf("no object exists at %s", action.Path)
	}
	if observed.Device != action.TargetIdentity.Device {
		return DecisionSkipGate, fmt.Sprintf("device at %s is %s, planned %s: the path is on a different filesystem than when it was planned", action.Path, observed.Device, action.TargetIdentity.Device)
	}
	if observed.Inode != action.TargetIdentity.Inode {
		return DecisionSkipGate, fmt.Sprintf("inode at %s is %s, planned %s: a different object now occupies the planned path", action.Path, observed.Inode, action.TargetIdentity.Inode)
	}
	plannedType, observedType := fileType(action.Metadata.Mode), fileType(observed.Mode)
	if plannedType != observedType {
		return DecisionSkipGate, fmt.Sprintf("object at %s is a %s, planned a %s", action.Path, observedType, plannedType)
	}
	if expected := expectedType(action); expected != "" && observedType != expected {
		return DecisionSkipGate, fmt.Sprintf("operation %s expects a %s and %s is a %s", action.Operation, expected, action.Path, observedType)
	}
	if observed.Mode != action.Metadata.Mode {
		return DecisionSkipGate, fmt.Sprintf("mode at %s is %#o, planned %#o", action.Path, observed.Mode, action.Metadata.Mode)
	}
	return DecisionAct, fmt.Sprintf("%s is the planned %s on device %s inode %s", action.Path, observedType, observed.Device, observed.Inode)
}

// fileType names the object kind encoded in a uint32(fs.FileMode). Symlink is
// called out by name because it is the substitution that matters most: apply
// never follows one, so a symlink appearing where a file was planned must stop
// the action rather than delete whatever it points at.
func fileType(mode uint32) string {
	m := fs.FileMode(mode)
	switch {
	case m&fs.ModeSymlink != 0:
		return "symlink"
	case m&fs.ModeDir != 0:
		return "directory"
	case m&fs.ModeDevice != 0:
		return "device"
	case m&fs.ModeNamedPipe != 0:
		return "fifo"
	case m&fs.ModeSocket != 0:
		return "socket"
	case m&fs.ModeIrregular != 0:
		return "irregular file"
	case m&fs.ModeType != 0:
		return "special file"
	default:
		return "file"
	}
}

func expectedType(action storageplan.Action) string {
	switch action.Operation {
	case "remove_file":
		// Symlinks are non-directory filesystem objects and are planned as
		// remove_file actions. Preserve the type in the plan metadata so an
		// originally planned symlink can be removed, while a symlink substituted
		// for a regular file still fails the apply-time type gate.
		if fs.FileMode(action.Metadata.Mode)&fs.ModeSymlink != 0 {
			return "symlink"
		}
		return "file"
	case "remove_directory":
		return "directory"
	default:
		return ""
	}
}
