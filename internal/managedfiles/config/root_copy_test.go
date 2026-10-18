package config

import (
	"errors"
	"strings"
	"testing"
)

const copyTarget = `"target":{"path":"/usr/local/libexec/example/guard.py","kind":"root_owned_copy","owner":"root","mode":"0755"}`
const symlinkTarget = `"target":{"path":"/home/example/.rc","kind":"symlink","link_style":"absolute"}`

func TestDecodeRootOwnedCopyTarget(t *testing.T) {
	config, err := Decode([]byte(strings.Replace(validDocument, symlinkTarget, copyTarget, 1)))
	if err != nil {
		t.Fatal(err)
	}
	target := config.References["shell"].Target
	if !target.VerifyOnly() || target.Owner != "root" || target.PermissionBits() != 0o755 {
		t.Fatalf("target=%+v", target)
	}
	if symlink, err := Decode([]byte(validDocument)); err != nil || symlink.References["shell"].Target.VerifyOnly() {
		t.Fatalf("symlink target became verify-only: %+v err=%v", symlink, err)
	}
}

func TestDecodeRefusesUnsafeOrAmbiguousCopyTargets(t *testing.T) {
	for name, test := range map[string]struct{ target, code string }{
		"group-writable":   {`"target":{"path":"/usr/local/libexec/example/guard.py","kind":"root_owned_copy","owner":"root","mode":"0775"}`, "managed_files_config_target_mode_invalid"},
		"world-writable":   {`"target":{"path":"/usr/local/libexec/example/guard.py","kind":"root_owned_copy","owner":"root","mode":"0646"}`, "managed_files_config_target_mode_invalid"},
		"setuid":           {`"target":{"path":"/usr/local/libexec/example/guard.py","kind":"root_owned_copy","owner":"root","mode":"4755"}`, "managed_files_config_target_mode_invalid"},
		"three-digit-mode": {`"target":{"path":"/usr/local/libexec/example/guard.py","kind":"root_owned_copy","owner":"root","mode":"755"}`, "managed_files_config_target_mode_invalid"},
		"missing-mode":     {`"target":{"path":"/usr/local/libexec/example/guard.py","kind":"root_owned_copy","owner":"root"}`, "managed_files_config_target_mode_invalid"},
		"non-root-owner":   {`"target":{"path":"/usr/local/libexec/example/guard.py","kind":"root_owned_copy","owner":"example","mode":"0644"}`, "managed_files_config_target_invalid"},
		"copy-link-style":  {`"target":{"path":"/usr/local/libexec/example/guard.py","kind":"root_owned_copy","owner":"root","mode":"0644","link_style":"absolute"}`, "managed_files_config_target_invalid"},
		"symlink-mode":     {`"target":{"path":"/home/example/.rc","kind":"symlink","link_style":"absolute","mode":"0644"}`, "managed_files_config_target_invalid"},
		"unknown-kind":     {`"target":{"path":"/usr/local/libexec/example/guard.py","kind":"copy","owner":"root","mode":"0644"}`, "managed_files_config_target_invalid"},
		"relative-path":    {`"target":{"path":"usr/local/libexec/example/guard.py","kind":"root_owned_copy","owner":"root","mode":"0644"}`, "managed_files_config_target_invalid"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Decode([]byte(strings.Replace(validDocument, symlinkTarget, test.target, 1)))
			var configErr *Error
			if !errors.As(err, &configErr) || configErr.Code != test.code {
				t.Fatalf("err=%v want %s", err, test.code)
			}
		})
	}
}
