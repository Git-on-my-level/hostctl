package mutate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/lock"
	managedplan "github.com/Git-on-my-level/hostctl/internal/managedfiles/plan"
)

const (
	receiptSchemaVersion = "1.0"
	maxReceiptBytes      = 256 * 1024
)

type ActionReceipt struct {
	Name      string `json:"name"`
	State     string `json:"state"`
	UpdatedAt string `json:"updated_at"`
}

type Receipt struct {
	SchemaVersion string                   `json:"schema_version"`
	PlanDigest    string                   `json:"plan_digest"`
	Actions       map[string]ActionReceipt `json:"actions"`
}

type ActionReport struct {
	Name       string `json:"name"`
	TargetPath string `json:"target_path"`
	Operation  string `json:"operation"`
	Result     string `json:"result"`
	Reason     string `json:"reason"`
}

type Result struct {
	DryRun      bool           `json:"dry_run"`
	Mutated     bool           `json:"mutated"`
	Direction   string         `json:"direction"`
	PlanDigest  string         `json:"plan_digest"`
	ReceiptPath string         `json:"receipt_path"`
	Actions     []ActionReport `json:"actions"`
	Applied     int            `json:"applied"`
	Unchanged   int            `json:"unchanged"`
}

func Execute(artifact managedplan.Artifact, direction string, dryRun bool, now time.Time) (Result, error) {
	if direction != "forward" && direction != "reverse" {
		return Result{}, errors.New("direction must be forward or reverse")
	}
	receiptPath, err := ReceiptPath(artifact.Digest)
	if err != nil {
		return Result{}, err
	}
	result := Result{DryRun: dryRun, Direction: direction, PlanDigest: artifact.Digest, ReceiptPath: receiptPath, Actions: []ActionReport{}}
	if dryRun {
		var receipt Receipt
		if direction == "reverse" {
			receipt, err = loadReceipt(receiptPath, artifact)
			if err != nil {
				return result, fmt.Errorf("reversal receipt: %w", err)
			}
		}
		for _, index := range order(len(artifact.Actions), direction) {
			action := artifact.Actions[index]
			if direction == "reverse" {
				state := receipt.Actions[action.Name].State
				if state == "reversed" || (state == "" && hasRecordedOutcome(receipt)) {
					root, base, err := openActionRoot(action)
					if err != nil {
						return result, fmt.Errorf("action %s: %w", action.Name, err)
					}
					err = recheckTerminal(root, base, action, "reverse")
					_ = root.Close()
					if err != nil {
						return result, fmt.Errorf("action %s was not applied but host disagrees: %w", action.Name, err)
					}
					result.Unchanged++
					result.Actions = append(result.Actions, ActionReport{Name: action.Name, TargetPath: action.TargetPath, Operation: operation(direction, action.Prior.State), Result: "already_done", Reason: "action was never applied or already reversed"})
					continue
				}
				if state != "applied" {
					return result, fmt.Errorf("action %s cannot reverse from receipt state %q", action.Name, state)
				}
			}
			root, base, err := openActionRoot(action)
			if err != nil {
				return result, fmt.Errorf("action %s: %w", action.Name, err)
			}
			err = recheck(root, base, action, direction)
			if err == nil && (direction == "forward" || action.Prior.State == "wrong_link") {
				if _, stageErr := root.Lstat(tempName(artifact.Digest, action.Name)); !errors.Is(stageErr, fs.ErrNotExist) {
					if stageErr != nil {
						err = stageErr
					} else {
						err = errors.New("staging path already exists")
					}
				}
			}
			_ = root.Close()
			if err != nil {
				return result, fmt.Errorf("action %s: %w", action.Name, err)
			}
			result.Actions = append(result.Actions, ActionReport{Name: action.Name, TargetPath: action.TargetPath, Operation: operation(direction, action.Prior.State), Result: "would_apply", Reason: "all frozen preconditions revalidated"})
		}
		return result, nil
	}
	receipt, err := loadOrNewReceipt(receiptPath, artifact)
	if err != nil {
		return result, err
	}
	for _, action := range artifact.Actions {
		if state := receipt.Actions[action.Name].State; state == "applying" || state == "reversing" {
			return result, fmt.Errorf("action %s has uncertain prior outcome %s", action.Name, state)
		}
	}
	for _, index := range order(len(artifact.Actions), direction) {
		action := artifact.Actions[index]
		current := receipt.Actions[action.Name]
		if (direction == "forward" && current.State == "applied") || (direction == "reverse" && (current.State == "reversed" || (current.State == "" && hasRecordedOutcome(receipt)))) {
			root, base, err := openActionRoot(action)
			if err != nil {
				return result, fmt.Errorf("action %s: %w", action.Name, err)
			}
			err = recheckTerminal(root, base, action, direction)
			_ = root.Close()
			if err != nil {
				return result, fmt.Errorf("action %s recorded %s but host disagrees: %w", action.Name, current.State, err)
			}
			result.Unchanged++
			reason := "durable receipt and target agree"
			if direction == "reverse" && current.State == "" {
				reason = "action was never applied"
			}
			result.Actions = append(result.Actions, ActionReport{Name: action.Name, TargetPath: action.TargetPath, Operation: operation(direction, action.Prior.State), Result: "already_done", Reason: reason})
			continue
		}
		if direction == "reverse" && current.State != "applied" {
			return result, fmt.Errorf("action %s cannot reverse from receipt state %q", action.Name, current.State)
		}
		if direction == "forward" && current.State != "" && current.State != "reversed" {
			return result, fmt.Errorf("action %s cannot apply from receipt state %q", action.Name, current.State)
		}
		root, base, err := openActionRoot(action)
		if err != nil {
			return result, fmt.Errorf("action %s: %w", action.Name, err)
		}
		if err := recheck(root, base, action, direction); err != nil {
			_ = root.Close()
			return result, fmt.Errorf("action %s: %w", action.Name, err)
		}
		if direction == "forward" || action.Prior.State == "wrong_link" {
			if _, err := root.Lstat(tempName(artifact.Digest, action.Name)); !errors.Is(err, fs.ErrNotExist) {
				_ = root.Close()
				if err != nil {
					return result, fmt.Errorf("action %s staging path: %w", action.Name, err)
				}
				return result, fmt.Errorf("action %s staging path already exists", action.Name)
			}
		}
		intent := "applying"
		if direction == "reverse" {
			intent = "reversing"
		}
		previous, recorded := receipt.Actions[action.Name]
		receipt.Actions[action.Name] = ActionReceipt{Name: action.Name, State: intent, UpdatedAt: now.UTC().Format(time.RFC3339Nano)}
		if err := saveReceipt(receiptPath, receipt); err != nil {
			_ = root.Close()
			return result, fmt.Errorf("record action %s intent: %w", action.Name, err)
		}
		if err := mutate(root, base, action, direction, artifact.Digest); err != nil {
			// A failure that left the target as this call found it is a
			// known outcome, so the intent is withdrawn. A diverged target
			// keeps it and blocks retry.
			opposite := "reverse"
			if direction == "reverse" {
				opposite = "forward"
			}
			if recheckTerminal(root, base, action, opposite) == nil {
				if recorded {
					receipt.Actions[action.Name] = previous
				} else {
					delete(receipt.Actions, action.Name)
				}
				if saveErr := saveReceipt(receiptPath, receipt); saveErr != nil {
					err = errors.Join(err, fmt.Errorf("restore action %s receipt: %w", action.Name, saveErr))
				}
			}
			_ = root.Close()
			return result, fmt.Errorf("action %s mutation after durable intent: %w", action.Name, err)
		}
		if err := root.Close(); err != nil {
			return result, fmt.Errorf("action %s parent close: %w", action.Name, err)
		}
		terminal := "applied"
		if direction == "reverse" {
			terminal = "reversed"
		}
		receipt.Actions[action.Name] = ActionReceipt{Name: action.Name, State: terminal, UpdatedAt: now.UTC().Format(time.RFC3339Nano)}
		if err := saveReceipt(receiptPath, receipt); err != nil {
			return result, fmt.Errorf("record action %s outcome: %w", action.Name, err)
		}
		result.Mutated = true
		result.Applied++
		result.Actions = append(result.Actions, ActionReport{Name: action.Name, TargetPath: action.TargetPath, Operation: operation(direction, action.Prior.State), Result: terminal, Reason: "atomic target mutation and durable receipt completed"})
	}
	return result, nil
}

func hasRecordedOutcome(receipt Receipt) bool {
	for _, action := range receipt.Actions {
		if action.State == "applied" || action.State == "reversed" {
			return true
		}
	}
	return false
}

func ReceiptPath(digest string) (string, error) {
	if !managedplan.ValidDigest(digest) {
		return "", errors.New("invalid plan digest")
	}
	runtimeDir, err := lock.RuntimeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(runtimeDir, "receipts", "managed-files", strings.TrimPrefix(digest, "sha256:")+".json"), nil
}

func openActionRoot(action managedplan.Action) (*os.Root, string, error) {
	root, err := os.OpenRoot(filepath.Dir(action.TargetPath))
	if err != nil {
		return nil, "", fmt.Errorf("open parent: %w", err)
	}
	info, err := root.Lstat(".")
	if err != nil {
		_ = root.Close()
		return nil, "", err
	}
	identity, err := managedplan.IdentityFromInfo(info)
	if err != nil || !managedplan.SameIdentity(identity, action.Parent) {
		_ = root.Close()
		return nil, "", errors.New("parent identity changed since planning")
	}
	return root, filepath.Base(action.TargetPath), nil
}

func recheck(root *os.Root, base string, action managedplan.Action, direction string) error {
	if direction == "reverse" {
		return recheckCurrent(root, base, action)
	}
	if action.Prior.State == "absent" {
		if _, err := root.Lstat(base); errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		return errors.New("target is no longer absent")
	}
	info, err := root.Lstat(base)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return errors.New("target is no longer a symlink")
	}
	identity, err := managedplan.IdentityFromInfo(info)
	if err != nil {
		return err
	}
	if action.Prior.Identity == nil || action.Prior.LinkText == nil {
		return errors.New("prior symlink binding is incomplete")
	}
	if !managedplan.SameIdentity(identity, *action.Prior.Identity) {
		return errors.New("prior symlink identity changed")
	}
	link, err := root.Readlink(base)
	if err != nil {
		return err
	}
	if link != *action.Prior.LinkText {
		return errors.New("prior symlink text changed")
	}
	return nil
}

func recheckTerminal(root *os.Root, base string, action managedplan.Action, direction string) error {
	if direction == "forward" {
		return recheckCurrent(root, base, action)
	}
	if action.Prior.State == "absent" {
		if _, err := root.Lstat(base); errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		return errors.New("reversed target is not absent")
	}
	if action.Prior.LinkText == nil {
		return errors.New("prior symlink binding is incomplete")
	}
	link, err := root.Readlink(base)
	if err != nil {
		return err
	}
	if link != *action.Prior.LinkText {
		return errors.New("reversed link text differs")
	}
	return nil
}

func recheckCurrent(root *os.Root, base string, action managedplan.Action) error {
	info, err := root.Lstat(base)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return errors.New("target is not a symbolic link")
	}
	link, err := root.Readlink(base)
	if err != nil {
		return err
	}
	if link != action.DesiredLinkText {
		return errors.New("target is not the planned desired link")
	}
	return nil
}

// testBeforeMutate lets a test change the host between recheck and mutation.
var testBeforeMutate func(managedplan.Action)

func mutate(root *os.Root, base string, action managedplan.Action, direction, digest string) error {
	if testBeforeMutate != nil {
		testBeforeMutate(action)
	}
	if direction == "forward" {
		if action.Prior.State == "absent" {
			// Symlink fails on an existing name, where Rename would replace it.
			return root.Symlink(action.DesiredLinkText, base)
		}
		return replaceLink(root, base, tempName(digest, action.Name), action.DesiredLinkText)
	}
	if action.Prior.State == "absent" {
		if err := recheckCurrent(root, base, action); err != nil {
			return err
		}
		return root.Remove(base)
	}
	if action.Prior.LinkText == nil {
		return errors.New("prior symlink binding is incomplete")
	}
	return replaceLink(root, base, tempName(digest, action.Name), *action.Prior.LinkText)
}

func replaceLink(root *os.Root, base, temp, linkText string) error {
	if err := root.Symlink(linkText, temp); err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = root.Remove(temp)
		}
	}()
	if err := root.Rename(temp, base); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func tempName(digest, name string) string {
	return ".hostctl-link-" + strings.TrimPrefix(digest, "sha256:")[:12] + "-" + name
}

func order(count int, direction string) []int {
	indices := make([]int, count)
	for i := range indices {
		indices[i] = i
	}
	if direction == "reverse" {
		for left, right := 0, count-1; left < right; left, right = left+1, right-1 {
			indices[left], indices[right] = indices[right], indices[left]
		}
	}
	return indices
}

func operation(direction, prior string) string {
	if direction == "forward" {
		return "install_symlink"
	}
	if prior == "absent" {
		return "restore_absence"
	}
	return "restore_prior_symlink"
}

func loadOrNewReceipt(path string, artifact managedplan.Artifact) (Receipt, error) {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return Receipt{SchemaVersion: receiptSchemaVersion, PlanDigest: artifact.Digest, Actions: map[string]ActionReceipt{}}, nil
	} else if err != nil {
		return Receipt{}, err
	}
	data, err := readReceipt(path)
	if err != nil {
		return Receipt{}, err
	}
	return decodeReceipt(data, artifact)
}

func loadReceipt(path string, artifact managedplan.Artifact) (Receipt, error) {
	data, err := readReceipt(path)
	if err != nil {
		return Receipt{}, err
	}
	return decodeReceipt(data, artifact)
}

func readReceipt(path string) ([]byte, error) {
	if _, err := managedplan.InspectParent(filepath.Dir(path)); err != nil {
		return nil, fmt.Errorf("receipt directory is unsafe: %w", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&^fs.FileMode(0o600) != 0 || info.Size() > maxReceiptBytes {
		return nil, errors.New("receipt is not a bounded owner-only regular file")
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("receipt identity changed while opening")
	}
	st, ok := opened.Sys().(*syscall.Stat_t)
	if !opened.Mode().IsRegular() || opened.Mode().Perm()&^fs.FileMode(0o600) != 0 || !ok || int(st.Uid) != os.Geteuid() {
		return nil, errors.New("receipt is not a bounded owner-only regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxReceiptBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptBytes {
		return nil, errors.New("receipt exceeds byte bound")
	}
	after, err := file.Stat()
	if err != nil || !os.SameFile(opened, after) || after.Size() != int64(len(data)) {
		return nil, errors.New("receipt identity changed while reading")
	}
	return data, nil
}

func decodeReceipt(data []byte, artifact managedplan.Artifact) (Receipt, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var receipt Receipt
	if err := decoder.Decode(&receipt); err != nil {
		return Receipt{}, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return Receipt{}, errors.New("receipt contains multiple JSON documents")
	}
	if receipt.SchemaVersion != receiptSchemaVersion || receipt.PlanDigest != artifact.Digest || receipt.Actions == nil {
		return Receipt{}, errors.New("receipt binding is invalid")
	}
	allowed := map[string]bool{}
	for _, action := range artifact.Actions {
		allowed[action.Name] = true
	}
	for name, action := range receipt.Actions {
		if !allowed[name] || action.Name != name || (action.State != "applying" && action.State != "applied" && action.State != "reversing" && action.State != "reversed") {
			return Receipt{}, fmt.Errorf("receipt action %q is invalid", name)
		}
		if _, err := time.Parse(time.RFC3339Nano, action.UpdatedAt); err != nil {
			return Receipt{}, fmt.Errorf("receipt action %q timestamp is invalid", name)
		}
	}
	return receipt, nil
}

func saveReceipt(path string, receipt Receipt) error {
	runtimeDir, err := lock.RuntimeDir()
	if err != nil {
		return err
	}
	if _, err := managedplan.InspectParent(runtimeDir); err != nil {
		return fmt.Errorf("runtime directory is absent or unsafe: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, sub := range []string{filepath.Join(runtimeDir, "receipts"), dir} {
		subInfo, err := os.Lstat(sub)
		if err != nil {
			return err
		}
		st, ok := subInfo.Sys().(*syscall.Stat_t)
		if subInfo.Mode()&os.ModeSymlink != 0 || !subInfo.IsDir() || !ok || int(st.Uid) != os.Geteuid() {
			return fmt.Errorf("receipt directory %s is not an owned real directory", sub)
		}
		if err := os.Chmod(sub, 0o700); err != nil {
			return err
		}
	}
	data, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > maxReceiptBytes {
		return errors.New("receipt exceeds byte bound")
	}
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("refusing to replace non-regular receipt")
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	file, err := os.CreateTemp(dir, ".receipt-*")
	if err != nil {
		return err
	}
	temp := file.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(temp)
		}
	}()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(temp, path); err != nil {
		return err
	}
	cleanup = false
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
