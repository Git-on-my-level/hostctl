//go:build !darwin && !linux

package app

import (
	"runtime"

	"github.com/Git-on-my-level/hostctl/internal/managedfiles"
)

func defaultManagedFilesAdapter() managedfiles.Adapter {
	return managedfiles.Unsupported{Platform: runtime.GOOS}
}
