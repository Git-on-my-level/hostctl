//go:build linux

package app

import "github.com/Git-on-my-level/hostctl/internal/storage/linuxfs"

func defaultStorageAdapter() StorageAdapter { return linuxfs.New() }
