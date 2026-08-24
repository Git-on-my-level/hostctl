//go:build !darwin && !linux

package app

import (
	"runtime"

	"hostctl/internal/managedfiles"
)

func defaultManagedFilesAdapter() managedfiles.Adapter {
	return managedfiles.Unsupported{Platform: runtime.GOOS}
}
