//go:build darwin

package app

import "github.com/Git-on-my-level/hostctl/internal/storage/darwinapfs"

func defaultStorageAdapter() StorageAdapter { return darwinapfs.New() }
