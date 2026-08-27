package linuxstore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"hostctl/internal/secrets"
	secretconfig "hostctl/internal/secrets/config"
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
		return os.WriteFile(argv[len(argv)-1], data, 0o600)
	}
	if len(argv) >= 3 && argv[1] == "decrypt" {
		data, err := os.ReadFile(argv[2])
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
