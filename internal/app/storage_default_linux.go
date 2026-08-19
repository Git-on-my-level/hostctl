//go:build linux

package app

import "hostctl/internal/storage/linuxfs"

func defaultStorageAdapter() StorageAdapter { return linuxfs.New() }
