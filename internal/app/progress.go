package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Git-on-my-level/hostctl/internal/localstate"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
)

type evaluationCursor struct {
	DiscoveryFormat int                                    `json:"discovery_format,omitempty"`
	DiscoveryStats  discoveryCheckpointStats               `json:"discovery_stats"`
	LastClass       string                                 `json:"last_class,omitempty"`
	ConfigDigest    string                                 `json:"config_digest"`
	Last            map[string]string                      `json:"last"`
	Discovery       map[string]*storageeval.DiscoveryQueue `json:"discovery,omitempty"`
	DiscoveryParts  []string                               `json:"discovery_parts,omitempty"`
}

// Automatic cursor writes require the existing storage lock. The judge owns
// separate scheduling names under the short admission lock, without holding up
// cleanup. Config changes invalidate names, never gate evidence.
func evaluationSchedule(held *lock.Exclusive, scope, digest string) (*storageeval.Schedule, func() error, error) {
	guard := func() (func(), error) {
		if held != nil {
			return func() {}, held.Verify()
		}
		short, err := lock.AcquireAdmission()
		if err != nil {
			return nil, err
		}
		return func() { _ = short.Close() }, nil
	}
	unlock, err := guard()
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	dir, err := lock.RuntimeDir()
	if err != nil {
		return nil, nil, err
	}
	path := filepath.Join(dir, fmt.Sprintf("storage-cursor-%x.json", sha256.Sum256([]byte(scope))))
	cursor := evaluationCursor{}
	if err := localstate.Read(path, &cursor); err != nil && !os.IsNotExist(err) {
		return nil, nil, err
	}
	if err := readDiscoveryParts(path, &cursor); err != nil {
		return nil, nil, err
	}
	if cursor.ConfigDigest != digest {
		cursor = evaluationCursor{ConfigDigest: digest, DiscoveryStats: cursor.DiscoveryStats}
	}
	schedule := &storageeval.Schedule{Last: cursor.Last, Window: -1, Discovery: cursor.Discovery, LastClass: cursor.LastClass, CheckpointStats: cursor.DiscoveryStats}
	save := func() error {
		unlock, err := guard()
		if err != nil {
			return err
		}
		defer unlock()
		cursor.LastClass = schedule.LastClass
		cursor.Last = schedule.Last
		cursor.Discovery = schedule.Discovery
		return writeEvaluationCursor(path, cursor, &schedule.CheckpointStats)
	}
	return schedule, save, nil
}
func scheduledContext(ctx context.Context, schedule *storageeval.Schedule) context.Context {
	return storageeval.WithSchedule(ctx, schedule)
}
