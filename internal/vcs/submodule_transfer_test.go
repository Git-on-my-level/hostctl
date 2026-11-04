package vcs

import "testing"

func TestSubmoduleStatusSafeRejectsLocalChanges(t *testing.T) {
	clean := " 0123456789abcdef0123456789abcdef01234567 sub (heads/main)\n"
	if err := submoduleStatusSafe(clean); err != nil {
		t.Fatal(err)
	}
	uninit := "-0123456789abcdef0123456789abcdef01234567 sub\n"
	if err := submoduleStatusSafe(uninit); err != nil {
		t.Fatal(err)
	}
	if err := submoduleStatusSafe(""); err != nil {
		t.Fatal(err)
	}
	dirty := "+0123456789abcdef0123456789abcdef01234567 sub (heads/main)\n"
	if err := submoduleStatusSafe(dirty); err == nil {
		t.Fatal("dirty submodule was treated as transferable")
	}
	conflict := "U0123456789abcdef0123456789abcdef01234567 sub\n"
	if err := submoduleStatusSafe(conflict); err == nil {
		t.Fatal("conflicted submodule was treated as transferable")
	}
}
