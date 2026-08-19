//go:build darwin

package app

import "hostctl/internal/storage/darwinapfs"

func defaultStorageAdapter() StorageAdapter { return darwinapfs.New() }
