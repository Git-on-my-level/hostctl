package secrets_test

import (
	"context"
	"errors"
	"github.com/Git-on-my-level/hostctl/internal/secrets"
	"io"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/secrets/linuxstore"
)

func TestSupportsBackingUsesDeclaredBackingsNotAvailability(t *testing.T) {
	now := time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC)
	file := linuxstore.NewFileStore().Capabilities(now)
	if !secrets.SupportsBacking(file, "file") {
		t.Fatal("file adapter must support file backing")
	}
	if secrets.SupportsBacking(file, "os_keychain") || secrets.SupportsBacking(file, "hardware_sealed") {
		t.Fatal("file-only adapter must not admit other backings")
	}
	if secrets.SupportsBacking(nil, "file") || secrets.SupportsBacking(file, "") {
		t.Fatal("empty projection or backing must fail closed")
	}
	locked := linuxstore.NewFileStore().Capabilities(now)
	get := locked["secret_get"]
	get.Status, get.Executable, get.ProbeState = "unavailable", false, "failed"
	locked["secret_get"] = get
	if !secrets.SupportsBacking(locked, "file") {
		t.Fatal("locked get must not fail backing admission while secret_list remains degraded")
	}
	list := locked["secret_list"]
	list.Status, list.Executable, list.ProbeState = "unavailable", false, "failed"
	locked["secret_list"] = list
	if secrets.SupportsBacking(locked, "file") {
		t.Fatal("unavailable listing capability must not prove backing support")
	}
}

func TestSupportsBackingRequiresHardwareForSealedReferences(t *testing.T) {
	now := time.Now()
	adapter := &linuxstore.Adapter{Runner: backingProbe(false)}
	if !secrets.SupportsBacking(adapter.Capabilities(now), "file") {
		t.Fatal("file remains supported without TPM")
	}
	if secrets.SupportsBacking(adapter.Capabilities(now), "hardware_sealed") {
		t.Fatal("listed sealed backing without TPM must not authorize installation")
	}
	adapter.Runner = backingProbe(true)
	if !secrets.SupportsBacking(adapter.Capabilities(now), "hardware_sealed") {
		t.Fatal("direct positive TPM capability should support sealed backing")
	}
}

type backingProbe bool

func (p backingProbe) Run(_ context.Context, _ []string, _ io.Reader, out io.Writer) error {
	if !p {
		return errors.New("TPM unavailable")
	}
	_, err := io.WriteString(out, "yes\n")
	return err
}
