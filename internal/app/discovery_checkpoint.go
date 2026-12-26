package app

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Git-on-my-level/hostctl/internal/localstate"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"github.com/Git-on-my-level/hostctl/internal/strictjson"
)

// Shard scheduling names, never safety evidence. Publishing the small manifest
// last preserves the previous complete checkpoint if any part write fails.
// Each part is below localstate's unchanged 4 MiB cap, including JSON/base64.
const discoveryPartBytes = 1 << 20

// Both encoded and expanded sizes are bounded. Crossing either bound refuses
// publication/resume; it never truncates names or allows partial evaluation.
const discoveryMaxJSONBytes = 128 << 20
const discoveryMaxStoredBytes = 32 << 20
const discoveryFormat = 2

type discoveryCheckpointStats = storageeval.DiscoveryCheckpointStats

func readDiscoveryParts(path string, cursor *evaluationCursor) error {
	if cursor.DiscoveryFormat != 0 && cursor.DiscoveryFormat != discoveryFormat {
		return fmt.Errorf("unsupported discovery checkpoint format")
	}
	if cursor.DiscoveryFormat == discoveryFormat {
		stats := cursor.DiscoveryStats
		if cursor.Discovery != nil || stats.Format != discoveryFormat || stats.JSONBytes < 1 || stats.JSONBytes > discoveryMaxJSONBytes || stats.StoredBytes < 1 || stats.StoredBytes > discoveryMaxStoredBytes || stats.MaxJSONBytes != discoveryMaxJSONBytes || stats.MaxStoredBytes != discoveryMaxStoredBytes || len(cursor.DiscoveryParts) != (stats.StoredBytes+discoveryPartBytes-1)/discoveryPartBytes {
			return fmt.Errorf("invalid discovery checkpoint manifest or size limit")
		}
	}
	if cursor.Discovery != nil && len(cursor.DiscoveryParts) > 0 {
		return fmt.Errorf("ambiguous inline and multipart discovery checkpoint")
	}
	var data []byte
	seen := map[string]bool{}
	for _, name := range cursor.DiscoveryParts {
		if filepath.Base(name) != name || !strings.HasPrefix(name, filepath.Base(path)+".discovery-") || seen[name] {
			return fmt.Errorf("invalid discovery checkpoint part")
		}
		seen[name] = true
		var part []byte
		if err := localstate.Read(filepath.Join(filepath.Dir(path), name), &part); err != nil {
			return err
		}
		if len(part) > discoveryPartBytes {
			return fmt.Errorf("oversized discovery checkpoint part")
		}
		limit := discoveryMaxStoredBytes
		if cursor.DiscoveryFormat == 0 {
			limit = discoveryMaxJSONBytes
		}
		if len(data)+len(part) > limit {
			return fmt.Errorf("discovery checkpoint exceeds %d byte limit", limit)
		}
		data = append(data, part...)
	}
	if cursor.DiscoveryFormat == 0 {
		// Old frontiers contain files and stale per-child attribution. Validate
		// the complete legacy document before discarding scheduling names only.
		// Restart discovery; no cached found name becomes a candidate.
		if len(data) > 0 {
			if err := strictjson.Decode(data, &cursor.Discovery); err != nil {
				return err
			}
		}
		cursor.DiscoveryStats.DiscardedLegacy = len(cursor.Discovery) > 0
		cursor.Discovery = nil
		return nil
	}
	if len(data) == 0 {
		return fmt.Errorf("missing discovery checkpoint parts")
	}
	expanded, err := expandDiscoveryCheckpoint(data, discoveryMaxJSONBytes)
	if err != nil {
		return err
	}
	if len(expanded) != cursor.DiscoveryStats.JSONBytes || len(data) != cursor.DiscoveryStats.StoredBytes {
		return fmt.Errorf("discovery checkpoint size mismatch")
	}
	if err := strictjson.Decode(expanded, &cursor.Discovery); err != nil {
		return err
	}
	cursor.DiscoveryStats.DiscardedLegacy = false
	return nil
}

func expandDiscoveryCheckpoint(data []byte, limit int64) ([]byte, error) {
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	expanded, err := io.ReadAll(io.LimitReader(reader, limit+1))
	closeErr := reader.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if int64(len(expanded)) > limit {
		return nil, fmt.Errorf("discovery checkpoint exceeds %d expanded byte limit", limit)
	}
	return expanded, nil
}

func writeEvaluationCursor(path string, cursor evaluationCursor, stats ...*discoveryCheckpointStats) error {
	data, rawBytes, err := compressDiscoveryCheckpoint(cursor.Discovery, discoveryMaxJSONBytes, discoveryMaxStoredBytes)
	if err != nil {
		return err
	}
	cursor.DiscoveryFormat = discoveryFormat
	cursor.DiscoveryStats = discoveryCheckpointStats{Format: discoveryFormat, JSONBytes: rawBytes, StoredBytes: len(data), MaxJSONBytes: discoveryMaxJSONBytes, MaxStoredBytes: discoveryMaxStoredBytes, DiscardedLegacy: cursor.DiscoveryStats.DiscardedLegacy}
	return publishDiscoveryCursor(path, cursor, data, stats...)
}

func compressDiscoveryCheckpoint(discovery map[string]*storageeval.DiscoveryQueue, maxJSON, maxStored int) ([]byte, int, error) {
	data, err := json.Marshal(discovery)
	if err != nil {
		return nil, 0, err
	}
	if len(data) > maxJSON {
		return nil, 0, fmt.Errorf("discovery checkpoint expanded size %d exceeds %d byte limit", len(data), maxJSON)
	}
	var compressed bytes.Buffer
	zipper, err := gzip.NewWriterLevel(&compressed, gzip.BestSpeed)
	if err != nil {
		return nil, 0, err
	}
	if _, err := zipper.Write(data); err != nil {
		return nil, 0, err
	}
	if err := zipper.Close(); err != nil {
		return nil, 0, err
	}
	if compressed.Len() > maxStored {
		return nil, 0, fmt.Errorf("discovery checkpoint stored size %d exceeds %d byte limit", compressed.Len(), maxStored)
	}
	return compressed.Bytes(), len(data), nil
}

func publishDiscoveryCursor(path string, cursor evaluationCursor, data []byte, stats ...*discoveryCheckpointStats) error {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	prefix := base + ".discovery-" + hex.EncodeToString(nonce[:]) + "-"
	cursor.Discovery = nil
	cursor.DiscoveryParts = nil
	published := false
	cursorWriteStarted := false
	defer func() {
		if published || len(cursor.DiscoveryParts) == 0 {
			return
		}
		if cursorWriteStarted && cursorMayReferenceParts(path, cursor.DiscoveryParts) {
			return
		}
		for _, name := range cursor.DiscoveryParts {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}()
	for start := 0; start < len(data); start += discoveryPartBytes {
		end := start + discoveryPartBytes
		if end > len(data) {
			end = len(data)
		}
		name := fmt.Sprintf("%s%d.json", prefix, len(cursor.DiscoveryParts))
		if err := localstate.Write(filepath.Join(dir, name), data[start:end]); err != nil {
			return err
		}
		cursor.DiscoveryParts = append(cursor.DiscoveryParts, name)
	}
	cursorWriteStarted = true
	if err := localstate.Write(path, cursor); err != nil {
		return err
	}
	published = true
	for _, target := range stats {
		*target = cursor.DiscoveryStats
	}
	// Under the same scheduling lock, remove only our derived obsolete parts,
	// including any abandoned before an interrupted manifest publication.
	// Use ReadDir rather than filepath.Glob so metacharacters in dir cannot fail.
	keep := map[string]bool{}
	for _, name := range cursor.DiscoveryParts {
		keep[name] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	partPrefix := base + ".discovery-"
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, partPrefix) && strings.HasSuffix(name, ".json") && !keep[name] {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
	return nil
}

// cursorMayReferenceParts checks whether the on-disk cursor at path may still
// reference any of staged (for example, after localstate.Write renamed the
// cursor into place and then returned a post-rename directory-sync error).
// Unreadable cursors conservatively return true so live parts are never deleted;
// future successful publications sweep obsolete parts under the same lock.
func cursorMayReferenceParts(path string, staged []string) bool {
	var onDisk evaluationCursor
	if err := localstate.Read(path, &onDisk); err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	stagedSet := make(map[string]bool, len(staged))
	for _, name := range staged {
		stagedSet[name] = true
	}
	for _, name := range onDisk.DiscoveryParts {
		if stagedSet[name] {
			return true
		}
	}
	return false
}
