//go:build !darwin && !linux

package app

import "hostctl/internal/storage/darwinapfs"

// Unsupported build targets keep the package buildable for contract tests;
// the adapter itself fails closed before reporting host facts.
func defaultStorageAdapter() StorageAdapter { return darwinapfs.New() }
