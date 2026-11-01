//go:build darwin

package posix

import (
	"encoding/binary"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"testing"
)

// chmodACL adds one Darwin ACL entry with /bin/chmod +a. A user can add ACL
// entries to files it owns, so these fixtures need no privilege.
func chmodACL(t *testing.T, entry, path string) {
	t.Helper()
	if output, err := exec.Command("/bin/chmod", "+a", entry, path).CombinedOutput(); err != nil {
		t.Fatalf("chmod +a %q %s: %v: %s", entry, path, err, output)
	}
	t.Cleanup(func() { _ = exec.Command("/bin/chmod", "-N", path).Run() })
}

func TestInspectRootOwnedCopyRefusesTargetACLWriteGrant(t *testing.T) {
	for _, entry := range []string{"everyone allow write", "everyone allow append", "everyone allow delete", "everyone allow writesecurity", "everyone allow chown", "everyone allow writeattr", "everyone allow writeextattr"} {
		t.Run(entry, func(t *testing.T) {
			fixture := newCopyFixture(t)
			chmodACL(t, entry, fixture.target)
			observed := ownAdapter().Inspect(fixture.config, fixture.reference)
			if observed.State != "unsafe_acl" || observed.Copy.ACLState != "unsafe_grant" || !reflect.DeepEqual(observed.Copy.Mismatches, []string{"acl"}) {
				t.Fatalf("observation=%+v copy=%+v", observed, observed.Copy)
			}
		})
	}
}

func TestInspectRootOwnedCopyRefusesGrantToNamedUser(t *testing.T) {
	current, err := user.Current()
	if err != nil {
		t.Skip("current user name unavailable")
	}
	fixture := newCopyFixture(t)
	chmodACL(t, "user:"+current.Username+" allow write", fixture.target)
	if observed := ownAdapter().Inspect(fixture.config, fixture.reference); observed.State != "unsafe_acl" {
		t.Fatalf("observation=%+v copy=%+v", observed, observed.Copy)
	}
}

func TestInspectRootOwnedCopyAllowsHarmlessACLEntries(t *testing.T) {
	fixture := newCopyFixture(t)
	chmodACL(t, "everyone deny write,delete", fixture.target)
	chmodACL(t, "everyone allow read", fixture.target)
	observed := ownAdapter().Inspect(fixture.config, fixture.reference)
	if observed.State != "current" || observed.Copy.ACLState != "no_unsafe_grant" {
		t.Fatalf("observation=%+v copy=%+v", observed, observed.Copy)
	}
	plain := newCopyFixture(t)
	if observed := ownAdapter().Inspect(plain.config, plain.reference); observed.Copy.ACLState != "none" {
		t.Fatalf("copy=%+v", observed.Copy)
	}
}

func TestInspectRootOwnedCopyRefusesAncestorACLWriteGrant(t *testing.T) {
	for _, entry := range []string{"everyone allow add_file", "everyone allow add_subdirectory", "everyone allow delete_child"} {
		t.Run(entry, func(t *testing.T) {
			fixture := newCopyFixture(t)
			parent := filepath.Dir(fixture.target)
			chmodACL(t, entry, parent)
			observed := ownAdapter().Inspect(fixture.config, fixture.reference)
			if observed.State != "unsafe_parent" || observed.Copy.UnsafeParent == nil || *observed.Copy.UnsafeParent != parent || observed.Copy.UnsafeReason == nil || *observed.Copy.UnsafeReason != "acl" {
				t.Fatalf("observation=%+v copy=%+v", observed, observed.Copy)
			}
		})
	}
}

func TestInspectAbsentCopyKeepsAncestorACLDrift(t *testing.T) {
	fixture := newCopyFixture(t)
	if err := os.Remove(fixture.target); err != nil {
		t.Fatal(err)
	}
	chmodACL(t, "everyone allow add_file", filepath.Dir(fixture.target))
	observed := ownAdapter().Inspect(fixture.config, fixture.reference)
	if observed.State != "absent" || !reflect.DeepEqual(observed.Copy.Mismatches, []string{"parent"}) || *observed.Copy.UnsafeReason != "acl" {
		t.Fatalf("observation=%+v copy=%+v", observed, observed.Copy)
	}
}

// filesecReply builds a getattrlist reply with one attrreference_t pointing at
// a kauth_filesec holding the given entries, in host (little-endian) order.
func filesecReply(entries ...[24]byte) []byte {
	filesec := make([]byte, filesecHeaderBytes+len(entries)*aceBytes)
	binary.LittleEndian.PutUint32(filesec[0:4], kauthFilesecMagic)
	binary.LittleEndian.PutUint32(filesec[36:40], uint32(len(entries)))
	for i, entry := range entries {
		copy(filesec[filesecHeaderBytes+i*aceBytes:], entry[:])
	}
	reply := make([]byte, 12+len(filesec))
	binary.LittleEndian.PutUint32(reply[0:4], uint32(len(reply)))
	binary.LittleEndian.PutUint32(reply[4:8], 8)
	binary.LittleEndian.PutUint32(reply[8:12], uint32(len(filesec)))
	copy(reply[12:], filesec)
	return reply
}

func ace(guid [16]byte, flags, rights uint32) [24]byte {
	var entry [24]byte
	copy(entry[:16], guid[:])
	binary.LittleEndian.PutUint32(entry[16:20], flags)
	binary.LittleEndian.PutUint32(entry[20:24], rights)
	return entry
}

func TestClassifyExtendedSecurity(t *testing.T) {
	everyone := [16]byte{0xab, 0xcd, 0xef, 0xab, 0xcd, 0xef, 0xab, 0xcd, 0xef, 0xab, 0xcd, 0xef, 0, 0, 0, 0x0c}
	wheel := [16]byte{0xab, 0xcd, 0xef, 0xab, 0xcd, 0xef, 0xab, 0xcd, 0xef, 0xab, 0xcd, 0xef, 0, 0, 0, 0}
	for name, test := range map[string]struct {
		reply []byte
		want  string
	}{
		"no-attribute":     {reply: []byte{12, 0, 0, 0, 8, 0, 0, 0, 0, 0, 0, 0}, want: "none"},
		"no-entries":       {reply: filesecReply(), want: "none"},
		"root-write":       {reply: filesecReply(ace(rootUserGUID, kauthACEPermit, 1<<2)), want: "no_unsafe_grant"},
		"wheel-write":      {reply: filesecReply(ace(wheel, kauthACEPermit, 1<<2)), want: "unsafe_grant"},
		"everyone-read":    {reply: filesecReply(ace(everyone, kauthACEPermit, 1<<1)), want: "no_unsafe_grant"},
		"everyone-deny":    {reply: filesecReply(ace(everyone, 2, unsafeRights)), want: "no_unsafe_grant"},
		"generic-write":    {reply: filesecReply(ace(everyone, kauthACEPermit, 1<<23)), want: "unsafe_grant"},
		"inherit-only":     {reply: filesecReply(ace(everyone, kauthACEPermit|1<<8, 1<<6)), want: "unsafe_grant"},
		"second-entry-bad": {reply: filesecReply(ace(everyone, kauthACEPermit, 1<<1), ace(everyone, kauthACEPermit, 1<<13)), want: "unsafe_grant"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := classifyExtendedSecurity(append(test.reply, make([]byte, 64)...))
			if err != nil || got != test.want {
				t.Fatalf("got=%q err=%v want=%q", got, err, test.want)
			}
		})
	}
	badMagic := filesecReply(ace(everyone, kauthACEPermit, 1<<2))
	binary.LittleEndian.PutUint32(badMagic[12:16], 0x6dc12c01)
	truncated := filesecReply(ace(everyone, kauthACEPermit, 1<<2))
	binary.LittleEndian.PutUint32(truncated[48:52], 9)
	tooMany := filesecReply()
	binary.LittleEndian.PutUint32(tooMany[48:52], kauthACLMaxEntries+1)
	overlong := filesecReply()
	binary.LittleEndian.PutUint32(overlong[0:4], 1<<20)
	for name, reply := range map[string][]byte{"byte-swapped-magic": badMagic, "entries-past-end": truncated, "too-many-entries": tooMany, "length-past-buffer": overlong, "short": {1, 2, 3}} {
		t.Run(name, func(t *testing.T) {
			if got, err := classifyExtendedSecurity(reply); err == nil {
				t.Fatalf("malformed reply classified as %q", got)
			}
		})
	}
}
