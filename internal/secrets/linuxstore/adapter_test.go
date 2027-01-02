package linuxstore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/secrets"
	secretconfig "github.com/Git-on-my-level/hostctl/internal/secrets/config"
)

func TestFileWriteRoundtripAndOverwriteGate(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ref := secretconfig.Reference{Name: "api", Backing: "file", Item: secretconfig.Item{Path: filepath.Join(dir, "api")}}
	adapter := New()
	value := secrets.NewValue([]byte("file-secret-value"))
	defer value.Destroy()
	if err := adapter.Set(ref, value, false); err != nil {
		t.Fatal(err)
	}
	if err := adapter.Set(ref, value, false); !errors.Is(err, secrets.ErrOverwriteRequired) {
		t.Fatalf("second write error=%v", err)
	}
	stored, err := adapter.Get(ref)
	if err != nil {
		t.Fatal(err)
	}
	defer stored.Destroy()
	if !bytes.Equal(stored.Bytes(), value.Bytes()) {
		t.Fatal("file roundtrip changed bytes")
	}
}

type truncatingRunner struct{}

func (truncatingRunner) Run(_ context.Context, argv []string, stdin io.Reader, stdout io.Writer) error {
	if len(argv) >= 2 && argv[1] == "has-tpm2" {
		_, _ = io.WriteString(stdout, "yes\n")
		return nil
	}
	if len(argv) >= 2 && argv[1] == "encrypt" {
		data, _ := io.ReadAll(stdin)
		if len(data) > 128 {
			data = data[:128]
		}
		_, err := stdout.Write(data)
		return err
	}
	if len(argv) >= 3 && argv[1] == "decrypt" {
		data, err := io.ReadAll(stdin)
		if err != nil {
			return err
		}
		_, err = stdout.Write(data)
		return err
	}
	return errors.New("unexpected authority call")
}

func TestSealedWriteMakesSilentTruncationLoud(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ref := secretconfig.Reference{Name: "long", Backing: "hardware_sealed", Item: secretconfig.Item{Path: filepath.Join(dir, "long.cred")}}
	adapter := &Adapter{Runner: truncatingRunner{}}
	value := secrets.NewValue(bytes.Repeat([]byte("x"), 164))
	defer value.Destroy()
	if err := adapter.Set(ref, value, false); !errors.Is(err, secrets.ErrWriteMismatch) {
		t.Fatalf("truncated write error=%v", err)
	}
}

func TestGetRejectsOversizedFile(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	path := filepath.Join(dir, "value")
	os.WriteFile(path, bytes.Repeat([]byte("x"), secrets.MaxValueBytes+1), 0600)
	v, err := New().Get(secretconfig.Reference{Backing: "file", Item: secretconfig.Item{Path: path}})
	if err == nil || v != nil {
		t.Fatal("oversized secret was returned")
	}
}
func TestGetRejectsSymlinkAndFIFO(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	path := filepath.Join(dir, "value")
	os.WriteFile(path, []byte("x"), 0600)
	link := filepath.Join(dir, "link")
	os.Symlink(path, link)
	v, err := New().Get(secretconfig.Reference{Backing: "file", Item: secretconfig.Item{Path: link}})
	if err == nil || v != nil {
		t.Fatal("followed secret symlink")
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	v, err = New().Get(secretconfig.Reference{Backing: "file", Item: secretconfig.Item{Path: fifo}})
	if err == nil || v != nil {
		t.Fatal("accepted secret FIFO")
	}
}
func TestSecretOutputBoundedAndCleared(t *testing.T) {
	cancelled := false
	w := &secretOutput{limit: 8, cancel: func() { cancelled = true }}
	w.Write([]byte("secret"))
	_, err := w.Write(bytes.Repeat([]byte("x"), 100))
	if err == nil || !cancelled || len(w.data) > 8 {
		t.Fatal("overflow not bounded")
	}
	data := w.data
	w.destroy()
	for _, b := range data {
		if b != 0 {
			t.Fatal("buffer not cleared")
		}
	}
}

// Publish a competing value after the initial presence check but before commit.
type competingWriter struct{ target string }

func (r competingWriter) Run(ctx context.Context, argv []string, stdin io.Reader, stdout io.Writer) error {
	if len(argv) >= 2 && argv[1] == "encrypt" {
		if err := os.WriteFile(r.target, []byte("existing-authority-value"), 0600); err != nil {
			return err
		}
	}
	return (truncatingRunner{}).Run(ctx, argv, stdin, stdout)
}
func TestAbsentOnlyPublicationDoesNotClobberConcurrentWriter(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "credential")
	adapter := &Adapter{Runner: competingWriter{target: target}}
	ref := secretconfig.Reference{Name: "api", Backing: "hardware_sealed", Item: secretconfig.Item{Path: target}}
	value := secrets.NewValue([]byte("new-value"))
	defer value.Destroy()
	if err := adapter.Set(ref, value, false); !errors.Is(err, secrets.ErrOverwriteRequired) {
		t.Fatalf("error=%v", err)
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "existing-authority-value" {
		t.Fatal("overwrote competing writer", err)
	}
}

type panicRunner struct{}

func (panicRunner) Run(context.Context, []string, io.Reader, io.Writer) error {
	panic("file-only adapter invoked external authority")
}
func TestFileOnlyNeverInvokesSystemd(t *testing.T) {
	a := NewFileStore()
	a.Runner = panicRunner{}
	if a.sealedAvailable() {
		t.Fatal("file-only adapter claims hardware seal")
	}
	caps := a.Capabilities(time.Now())
	if c := caps["secret_get"].Constraints["hardware_backed"]; c.Basis != "implementation" || c.Value != false {
		t.Fatal("file-only hardware assurance must not claim a TPM probe")
	}
	ref := secretconfig.Reference{Backing: "hardware_sealed", Item: secretconfig.Item{Path: filepath.Join(t.TempDir(), "sealed")}}
	if _, err := a.Presence(ref); !errors.Is(err, secrets.ErrBackingUnsupported) {
		t.Fatal("unsupported backing accepted")
	}
}

func TestSecretOutputConcurrentSnapshotAndDestroy(t *testing.T) {
	w := &secretOutput{limit: 128}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			_, _ = w.Write([]byte("abcd"))
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			_, _ = w.snapshot()
		}
	}()
	wg.Wait()
	w.destroy()
	if snap, _ := w.snapshot(); len(snap) != 0 {
		t.Fatalf("destroy left %d bytes", len(snap))
	}
}

// swappingRunner replaces the stage name with a symlink while sealing.
type swappingRunner struct{ dir, victim string }

func (r swappingRunner) Run(ctx context.Context, argv []string, stdin io.Reader, stdout io.Writer) error {
	if len(argv) >= 2 && argv[1] == "encrypt" {
		stages, err := filepath.Glob(filepath.Join(r.dir, ".hostctl-secret-stage-*"))
		if err != nil || len(stages) != 1 {
			return errors.New("stage not found")
		}
		if err := os.Remove(stages[0]); err != nil {
			return err
		}
		if err := os.Symlink(r.victim, stages[0]); err != nil {
			return err
		}
	}
	return (truncatingRunner{}).Run(ctx, argv, stdin, stdout)
}

func TestSetDoesNotFollowReplacedStage(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(dir, "keep")
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	ref := secretconfig.Reference{Name: "api", Backing: "hardware_sealed", Item: secretconfig.Item{Path: filepath.Join(dir, "api.cred")}}
	adapter := &Adapter{Runner: swappingRunner{dir: dir, victim: victim}}
	value := secrets.NewValue([]byte("secret-bytes"))
	defer value.Destroy()
	if err := adapter.Set(ref, value, false); err == nil {
		t.Fatal("set succeeded with a replaced stage")
	}
	data, err := os.ReadFile(victim)
	if err != nil || string(data) != "keep" {
		t.Fatalf("victim=%q err=%v", data, err)
	}
	if info, err := os.Stat(victim); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("victim mode changed: %v %v", info, err)
	}
}
