package claims

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/lock"
)

func TestCoordinatedPublicationAndLockIdentity(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	path, err := lock.LockPath("storage")
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Dir(path), 0700)
	os.WriteFile(path, nil, 0600)
	held, err := lock.AcquireExclusive("storage")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	now := time.Now().UTC()
	document := filepath.Join(root, "claims.json")
	os.Chmod(root, 0700)
	d := Document{Protocol: Protocol, AuthorityID: "harness", GeneratedAt: now.Format(time.RFC3339), TTLSeconds: 300, CoverageRoots: []string{root}, Claims: []Claim{}}
	if err := PublishCoordinated(held, document, d); err != nil {
		t.Fatal(err)
	}
	probe := Ask(document, "harness", now)
	if err := VerifyCoordination(probe, held); err != nil {
		t.Fatal(err)
	}
	if contender, err := lock.AcquireExclusive("storage"); err == nil {
		contender.Close()
		t.Fatal("start raced cleanup lock")
	}
	probe.Document.Coordination = nil
	if VerifyCoordination(probe, held) == nil {
		t.Fatal("legacy observation-only document authorized deletion")
	}
	if err := PublishCoordinated(nil, document, d); err == nil {
		t.Fatal("unlocked publication")
	}
	// Replacing the inode cannot preserve an old coordination attestation.
	os.Rename(path, path+".old")
	os.WriteFile(path, nil, 0600)
	if VerifyCoordination(Ask(document, "harness", now), held) == nil {
		t.Fatal("replaced lock authorized deletion")
	}
}
