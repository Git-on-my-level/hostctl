package linuxstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/secrets"
	secretconfig "github.com/Git-on-my-level/hostctl/internal/secrets/config"
)

type Runner interface {
	Run(context.Context, []string, io.Reader, io.Writer) error
}

type systemRunner struct{}

func (systemRunner) Run(ctx context.Context, argv []string, stdin io.Reader, stdout io.Writer) error {
	if len(argv) == 0 {
		return errors.New("empty command")
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return err
	}
	command := exec.CommandContext(ctx, path, argv[1:]...)
	command.WaitDelay = time.Second
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		if command.Process == nil {
			return os.ErrProcessDone
		}
		if err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return os.ErrProcessDone
	}
	command.Stdin = stdin
	command.Stdout = stdout
	command.Stderr = io.Discard
	command.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	if err := command.Run(); err != nil {
		return fmt.Errorf("credential authority failed")
	}
	return nil
}

type Adapter struct {
	Runner  Runner
	Timeout time.Duration
	// FileOnly reuses the POSIX store without probing or enabling systemd/TPM.
	FileOnly bool
}

func New() *Adapter { return &Adapter{Runner: systemRunner{}, Timeout: 10 * time.Second} }

func NewFileStore() *Adapter { return &Adapter{FileOnly: true} }

func (a *Adapter) ID() string {
	if a.FileOnly {
		return "secrets/posix-file"
	}
	return "secrets/linux-file-sealed"
}

func (a *Adapter) Capabilities(now time.Time) contract.CapabilitySet {
	sealed := a.sealedAvailable()
	backings := []string{"file", "hardware_sealed"}
	evidence := fmt.Sprintf("systemd-creds TPM2 availability=%t", sealed)
	hardware := secrets.Probe(sealed, "systemd-creds has-tpm2 probe")
	if a.FileOnly {
		backings = []string{"file"}
		hardware = secrets.Implementation(false, "plain POSIX file backing has no hardware seal")
		evidence = "POSIX file backing only; no hardware seal or session dependency"
	}
	status := "degraded"
	probeState := "complete"
	if !sealed && !a.FileOnly {
		probeState = "partial"
	}
	common := func(constraints map[string]contract.Constraint) contract.Capability {
		return contract.Capability{Status: status, Executable: true, Constraints: constraints, ProbedAt: now.UTC().Format(time.RFC3339), ValidUntil: now.Add(30 * time.Second).UTC().Format(time.RFC3339), ProbeState: probeState}
	}
	return contract.CapabilitySet{
		"secret_list": common(map[string]contract.Constraint{
			"backing":           secrets.Probe(backings, evidence),
			"enumeration_scope": secrets.Implementation("prescribed_references", "adapter enumerates only config references"),
		}),
		"secret_presence": common(map[string]contract.Constraint{
			"prompt_risk":      secrets.Implementation(false, "lstat and metadata checks never prompt"),
			"attribute_source": secrets.Probe("filesystem_metadata", "filesystem metadata is consulted directly"),
		}),
		"secret_verify": common(map[string]contract.Constraint{
			"prompt_risk":                  secrets.Implementation(false, "file and systemd-creds reads are non-interactive"),
			"receipt_check":                secrets.Implementation(true, "hostctl compares each retrieved value with its receipt"),
			"requires_interactive_session": secrets.Implementation(false, "headless store has no GUI-session dependency"),
		}),
		"secret_get": common(map[string]contract.Constraint{
			"backing":                      secrets.Probe(backings, evidence),
			"hardware_backed":              hardware,
			"encrypted_at_rest":            secrets.Unknown("per_reference"),
			"access_control":               secrets.Implementation("any_same_user_process", "owner-only files are readable by the owning account"),
			"requires_interactive_session": secrets.Implementation(false, "headless store has no GUI-session dependency"),
			"unlock_state":                 secrets.Probe("not_applicable", "no session-bound unlock state"),
			"prompt_risk":                  secrets.Implementation(false, "adapter never invokes an interactive channel"),
		}),
		"secret_set": common(map[string]contract.Constraint{
			"backing":                      secrets.Probe(backings, evidence),
			"hardware_backed":              hardware,
			"encrypted_at_rest":            secrets.Unknown("per_reference"),
			"access_control":               secrets.Implementation("any_same_user_process", "owner-only files are readable by the owning account"),
			"requires_interactive_session": secrets.Implementation(false, "headless store has no GUI-session dependency"),
			"unlock_state":                 secrets.Probe("not_applicable", "no session-bound unlock state"),
			"prompt_risk":                  secrets.Implementation(false, "adapter never invokes an interactive channel"),
			"write_verification":           secrets.Implementation("same_invocation_byte_compare", "all adapter write paths read and byte-compare before success"),
			"max_value_bytes":              secrets.Implementation(secrets.MaxValueBytes, "input is bounded before any authority call"),
			"value_encoding":               secrets.Implementation("arbitrary_bytes", "file and sealed channels preserve exact bytes"),
		}),
	}
}

func (a *Adapter) Assurance(ref secretconfig.Reference) map[string]contract.Constraint {
	if ref.Backing == "hardware_sealed" {
		available := a.sealedAvailable()
		return map[string]contract.Constraint{
			"backing":           secrets.Implementation("hardware_sealed", "reference selects the sealed backing"),
			"hardware_backed":   secrets.Probe(available, fmt.Sprintf("systemd-creds TPM2 availability=%t", available)),
			"encrypted_at_rest": secrets.Implementation(available, "systemd-creds TPM2 encryption is required for sealed writes"),
			"access_control":    secrets.Implementation("any_same_user_process", "unseal runs as the owning account"),
		}
	}
	return map[string]contract.Constraint{
		"backing":           secrets.Implementation("file", "reference selects the owner-only file backing"),
		"hardware_backed":   secrets.Implementation(false, "plain file backing has no hardware seal"),
		"encrypted_at_rest": secrets.Unknown("volume_dependent"),
		"access_control":    secrets.Implementation("any_same_user_process", "mode 0600 file under a mode 0700 directory"),
	}
}

func (a *Adapter) WriteAssurance(ref secretconfig.Reference) map[string]contract.Constraint {
	return a.Assurance(ref)
}

func (a *Adapter) Presence(ref secretconfig.Reference) (secrets.Presence, error) {
	if ref.Backing != "file" && (ref.Backing != "hardware_sealed" || a.FileOnly) {
		return secrets.Presence{State: "indeterminate", Attributes: map[string]any{}}, secrets.ErrBackingUnsupported
	}
	info, err := os.Lstat(ref.Item.Path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return secrets.Presence{State: "absent", Attributes: map[string]any{"backing": ref.Backing}}, nil
		}
		return secrets.Presence{State: "indeterminate", Attributes: map[string]any{"backing": ref.Backing}}, fmt.Errorf("inspect secret item: %w", secrets.ErrIndeterminate)
	}
	if err := secureFile(ref.Item.Path, info); err != nil {
		return secrets.Presence{State: "indeterminate", Attributes: map[string]any{"backing": ref.Backing}}, err
	}
	return secrets.Presence{State: "present_unread", Attributes: map[string]any{"backing": ref.Backing, "mode": "0600"}}, nil
}

func (a *Adapter) Get(ref secretconfig.Reference) (*secrets.Value, error) {
	presence, err := a.Presence(ref)
	if err != nil {
		return nil, err
	}
	if presence.State == "absent" {
		return nil, secrets.ErrAbsent
	}

	fd, err := syscall.Open(ref.Item.Path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open secret item: %w", secrets.ErrIndeterminate)
	}
	file := os.NewFile(uintptr(fd), ref.Item.Path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, secrets.ErrIndeterminate
	}
	if err := secureFile(ref.Item.Path, info); err != nil {
		return nil, err
	}
	if ref.Backing == "file" {
		data, err := io.ReadAll(io.LimitReader(file, secrets.MaxValueBytes+1))
		defer zero(data)
		if err != nil || len(data) > secrets.MaxValueBytes {
			return nil, fmt.Errorf("secret read failed or exceeded capacity: %w", secrets.ErrIndeterminate)
		}
		return secrets.NewValue(data), nil
	}
	if !a.sealedAvailable() {
		return nil, secrets.ErrBackingUnsupported
	}
	// Read the verified descriptor, not the path a second time. Bound ciphertext
	// as well as plaintext so a malformed backing cannot stream forever.
	if info.Size() > secrets.MaxValueBytes+(64<<10) {
		return nil, secrets.ErrIndeterminate
	}
	ctx, cancel := context.WithTimeout(context.Background(), a.timeout())
	defer cancel()
	out := &secretOutput{limit: secrets.MaxValueBytes, cancel: cancel}
	defer out.destroy()
	err = a.runner().Run(ctx, []string{"systemd-creds", "decrypt", "--name=" + ref.Name, "-", "-"}, io.LimitReader(file, secrets.MaxValueBytes+(64<<10)+1), out)
	data, overflow := out.snapshot()
	defer zero(data)
	if err != nil || overflow {
		return nil, fmt.Errorf("unseal failed or exceeded capacity: %w", secrets.ErrIndeterminate)
	}
	return secrets.NewValue(data), nil
}

func (a *Adapter) Set(ref secretconfig.Reference, value *secrets.Value, overwrite bool) error {
	if value == nil || value.Len() == 0 || value.Len() > secrets.MaxValueBytes {
		return fmt.Errorf("secret value length is outside the verified bound")
	}
	presence, err := a.Presence(ref)
	if err != nil && !errors.Is(err, secrets.ErrAbsent) {
		return err
	}
	if presence.State != "absent" && !overwrite {
		return secrets.ErrOverwriteRequired
	}
	if err := secureDirectory(filepath.Dir(ref.Item.Path)); err != nil {
		return err
	}
	stage, err := os.CreateTemp(filepath.Dir(ref.Item.Path), ".hostctl-secret-stage-*")
	if err != nil {
		return fmt.Errorf("stage secret item")
	}
	stagePath := stage.Name()
	defer os.Remove(stagePath)
	if err := stage.Chmod(0o600); err != nil {
		_ = stage.Close()
		return fmt.Errorf("secure staged secret item")
	}
	if ref.Backing == "file" {
		if _, err := stage.Write(value.Bytes()); err != nil {
			_ = stage.Close()
			return fmt.Errorf("write staged secret item")
		}
		if err := stage.Sync(); err != nil {
			_ = stage.Close()
			return fmt.Errorf("sync staged secret item")
		}
		if err := stage.Close(); err != nil {
			return fmt.Errorf("close staged secret item")
		}
	} else if ref.Backing == "hardware_sealed" {
		if err := stage.Close(); err != nil {
			return fmt.Errorf("close staged secret item")
		}
		if !a.sealedAvailable() {
			return secrets.ErrBackingUnsupported
		}
		ctx, cancel := context.WithTimeout(context.Background(), a.timeout())
		err := a.runner().Run(ctx, []string{"systemd-creds", "encrypt", "--with-key=tpm2", "--name=" + ref.Name, "-", stagePath}, bytes.NewReader(value.Bytes()), io.Discard)
		cancel()
		if err != nil {
			return fmt.Errorf("seal secret item: %w", secrets.ErrIndeterminate)
		}
		sealedFD, err := syscall.Open(stagePath, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
		if err != nil {
			return fmt.Errorf("open sealed secret item for sync")
		}
		sealedFile := os.NewFile(uintptr(sealedFD), stagePath)
		if err := sealedFile.Chmod(0o600); err != nil {
			_ = sealedFile.Close()
			return fmt.Errorf("secure sealed secret item")
		}
		if err := sealedFile.Sync(); err != nil {
			_ = sealedFile.Close()
			return fmt.Errorf("sync sealed secret item")
		}
		if err := sealedFile.Close(); err != nil {
			return fmt.Errorf("close sealed secret item")
		}
	} else {
		_ = stage.Close()
		return secrets.ErrBackingUnsupported
	}
	if overwrite {
		if err := os.Rename(stagePath, ref.Item.Path); err != nil {
			return fmt.Errorf("activate secret item")
		}
	} else {
		// Link publishes atomically only if absent, unlike Rename which can replace
		// a value created by a non-hostctl writer after the presence check.
		if err := os.Link(stagePath, ref.Item.Path); err != nil {
			if errors.Is(err, fs.ErrExist) {
				return secrets.ErrOverwriteRequired
			}
			return fmt.Errorf("activate secret item without overwrite")
		}
	}
	directory, err := os.Open(filepath.Dir(ref.Item.Path))
	if err != nil {
		return fmt.Errorf("open store for durability sync")
	}
	syncErr := directory.Sync()
	_ = directory.Close()
	if syncErr != nil {
		return fmt.Errorf("sync secret store directory")
	}
	stored, err := a.Get(ref)
	if err != nil {
		return fmt.Errorf("roundtrip read failed: %w", secrets.ErrWriteMismatch)
	}
	defer stored.Destroy()
	if !bytes.Equal(stored.Bytes(), value.Bytes()) {
		return secrets.ErrWriteMismatch
	}
	return nil
}

func (a *Adapter) sealedAvailable() bool {
	if a.FileOnly {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), a.timeout())
	defer cancel()
	out := &secretOutput{limit: 4096, cancel: cancel}
	defer out.destroy()
	err := a.runner().Run(ctx, []string{"systemd-creds", "has-tpm2"}, nil, out)
	data, overflow := out.snapshot()
	defer zero(data)
	if err != nil || overflow {
		return false
	}
	return bytes.HasPrefix(bytes.TrimSpace(data), []byte("yes"))
}

func (a *Adapter) runner() Runner {
	if a.Runner == nil {
		return systemRunner{}
	}
	return a.Runner
}

func (a *Adapter) timeout() time.Duration {
	if a.Timeout <= 0 {
		return 10 * time.Second
	}
	return a.Timeout
}

func secureDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect secret store directory: %w", secrets.ErrInsecureStore)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		return fmt.Errorf("secret store directory is not owner-only: %w", secrets.ErrInsecureStore)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return fmt.Errorf("secret store directory owner differs: %w", secrets.ErrInsecureStore)
	}
	return nil
}

func secureFile(path string, info fs.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return fmt.Errorf("secret item is not an owner-only regular file: %w", secrets.ErrInsecureStore)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return fmt.Errorf("secret item owner differs: %w", secrets.ErrInsecureStore)
	}
	return secureDirectory(filepath.Dir(path))
}

func zero(value []byte) {
	for i := range value {
		value[i] = 0
	}
}

// secretOutput refuses overflow without ever retaining more than limit bytes.
// The caller owns and clears the buffer on both success and every failure.
type secretOutput struct {
	mu       sync.Mutex
	data     []byte
	limit    int
	overflow bool
	cancel   context.CancelFunc
}

func (w *secretOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(p) > w.limit-len(w.data) {
		w.overflow = true
		if w.cancel != nil {
			w.cancel()
		}
		return 0, secrets.ErrIndeterminate
	}
	w.data = append(w.data, p...)
	return len(p), nil
}
func (w *secretOutput) snapshot() ([]byte, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]byte(nil), w.data...), w.overflow
}
func (w *secretOutput) destroy() {
	w.mu.Lock()
	defer w.mu.Unlock()
	zero(w.data)
	w.data = nil
}
