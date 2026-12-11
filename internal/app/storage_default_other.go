//go:build !darwin && !linux

package app

import "github.com/Git-on-my-level/hostctl/internal/storage/darwinapfs"

// Unsupported build targets keep the package buildable for contract tests;
// the adapter itself fails closed before reporting host facts.
func defaultStorageAdapter() StorageAdapter { return darwinapfs.New() }
