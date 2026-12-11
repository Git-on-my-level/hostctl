// Package darwinstore routes explicit file prescriptions to a headless POSIX
// store and Keychain prescriptions to the unchanged native session authority.
package darwinstore

import (
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/secrets"
	secretconfig "github.com/Git-on-my-level/hostctl/internal/secrets/config"
	"github.com/Git-on-my-level/hostctl/internal/secrets/darwinkeychain"
	"github.com/Git-on-my-level/hostctl/internal/secrets/linuxstore"
	"time"
)

type Adapter struct {
	Keychain secrets.Adapter
	File     secrets.Adapter
}

func New() *Adapter         { return &Adapter{Keychain: darwinkeychain.New(), File: linuxstore.NewFileStore()} }
func (*Adapter) ID() string { return "secrets/darwin-keychain-file" }
func (a *Adapter) ForReference(ref secretconfig.Reference) secrets.Adapter {
	if ref.Backing == "os_keychain" {
		return a.Keychain
	}
	// The file-only adapter refuses every other backing, including hardware_sealed.
	return a.File
}
func (a *Adapter) Capabilities(now time.Time) contract.CapabilitySet {
	// Aggregate discovery advertises only the always-headless file scope. Exact
	// reference admission and native operations use the selected adapter instead.
	set := a.File.Capabilities(now)
	for key, cap := range set {
		cap.Status = "degraded"
		cap.Constraints["scope"] = secrets.Implementation("file_backing_only", "Keychain availability is session-dependent; resolve checks the prescribed backing")
		set[key] = cap
	}
	return set
}
func (a *Adapter) Assurance(ref secretconfig.Reference) map[string]contract.Constraint {
	return a.ForReference(ref).Assurance(ref)
}
func (a *Adapter) WriteAssurance(ref secretconfig.Reference) map[string]contract.Constraint {
	return a.ForReference(ref).WriteAssurance(ref)
}
func (a *Adapter) Presence(ref secretconfig.Reference) (secrets.Presence, error) {
	return a.ForReference(ref).Presence(ref)
}
func (a *Adapter) Get(ref secretconfig.Reference) (*secrets.Value, error) {
	return a.ForReference(ref).Get(ref)
}
func (a *Adapter) Set(ref secretconfig.Reference, value *secrets.Value, overwrite bool) error {
	return a.ForReference(ref).Set(ref, value, overwrite)
}
