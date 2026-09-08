package app

import (
	"errors"
	"os/user"
	"testing"
)

func TestSystemSupervisorOwnerUsesAccountDatabaseNotCallerHome(t *testing.T) {
	t.Setenv("HOME", "/administrator")
	t.Setenv("SUDO_USER", "someone-else")
	owner, err := resolveSystemOwnerWith("worker", func(name string) (*user.User, error) {
		if name != "worker" {
			t.Fatalf("lookup used caller identity: %s", name)
		}
		return &user.User{Username: "worker", Uid: "501", Gid: "20", HomeDir: "/Users/worker"}, nil
	})
	if err != nil || owner.Name != "worker" || owner.UID != 501 || owner.Home != "/Users/worker" {
		t.Fatalf("owner=%+v err=%v", owner, err)
	}
}

func TestSystemSupervisorOwnerRejectsUnresolvedOrAmbiguousIdentity(t *testing.T) {
	cases := []struct {
		name    string
		account *user.User
		err     error
	}{
		{"worker", nil, errors.New("lookup unavailable")},
		{"worker", nil, nil},
		{"worker", &user.User{Username: "different", Uid: "501", Gid: "20", HomeDir: "/Users/worker"}, nil},
		{"worker", &user.User{Username: "worker", Uid: "0", Gid: "20", HomeDir: "/Users/worker"}, nil},
		{"worker", &user.User{Username: "worker", Uid: "0501", Gid: "20", HomeDir: "/Users/worker"}, nil},
		{"worker", &user.User{Username: "worker", Uid: "501", Gid: "-1", HomeDir: "/Users/worker"}, nil},
		{"worker", &user.User{Username: "worker", Uid: "501", Gid: "20", HomeDir: "/Users/../root"}, nil},
		{"worker", &user.User{Username: "worker", Uid: "501", Gid: "20", HomeDir: "/"}, nil},
	}
	for i, tc := range cases {
		if _, err := resolveSystemOwnerWith(tc.name, func(string) (*user.User, error) { return tc.account, tc.err }); err == nil {
			t.Errorf("case %d accepted ambiguous owner", i)
		}
	}
	for _, name := range []string{"", "root", " worker"} {
		if _, err := resolveSystemOwnerWith(name, func(string) (*user.User, error) { t.Fatal("invalid owner reached lookup"); return nil, nil }); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
}
