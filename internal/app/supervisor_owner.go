package app

import (
	"fmt"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Git-on-my-level/hostctl/internal/supervisor"
)

// resolveSystemOwner binds a prescription's account name to the native account
// database. It never infers the intended owner from the administrator's HOME,
// SUDO_USER, or current GUI session.
func resolveSystemOwner(name string) (supervisor.SystemOwner, error) {
	return resolveSystemOwnerWith(name, user.Lookup)
}

func resolveSystemOwnerWith(name string, lookup func(string) (*user.User, error)) (supervisor.SystemOwner, error) {
	empty := supervisor.SystemOwner{}
	if name == "" || name == "root" || strings.TrimSpace(name) != name {
		return empty, fmt.Errorf("system supervisor requires an explicit non-root account name")
	}
	account, err := lookup(name)
	if err != nil {
		return empty, fmt.Errorf("resolve supervisor account: %w", err)
	}
	if account == nil || account.Username != name {
		return empty, fmt.Errorf("native account identity does not match prescribed owner")
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil || uid <= 0 || strconv.Itoa(uid) != account.Uid {
		return empty, fmt.Errorf("supervisor owner must resolve to a canonical nonzero UID")
	}
	gid, err := strconv.Atoi(account.Gid)
	if err != nil || gid < 0 || strconv.Itoa(gid) != account.Gid {
		return empty, fmt.Errorf("supervisor owner must resolve to a canonical GID")
	}
	home := account.HomeDir
	if !filepath.IsAbs(home) || filepath.Clean(home) != home || home == "/" || strings.ContainsAny(home, "\x00\r\n") {
		return empty, fmt.Errorf("supervisor owner home is not a clean absolute account home")
	}
	return supervisor.SystemOwner{Name: name, UID: uid, GID: gid, Home: home}, nil
}
