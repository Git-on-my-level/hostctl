//go:build darwin

package app

import (
	"hostctl/internal/managedfiles"
	"hostctl/internal/managedfiles/posix"
)

func defaultManagedFilesAdapter() managedfiles.Adapter { return posix.New("darwin") }
