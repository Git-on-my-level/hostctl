//go:build darwin

package app

import (
	"github.com/Git-on-my-level/hostctl/internal/managedfiles"
	"github.com/Git-on-my-level/hostctl/internal/managedfiles/posix"
)

func defaultManagedFilesAdapter() managedfiles.Adapter { return posix.New("darwin") }
