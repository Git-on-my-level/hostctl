package app

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"hostctl/internal/localstate"
	"hostctl/internal/strictjson"
)

// Shard scheduling names, never safety evidence. Publishing the small manifest
// last preserves the previous complete checkpoint if any part write fails.
// Each part is below localstate's unchanged 4 MiB cap, including JSON/base64.
const discoveryPartBytes = 1 << 20

func readDiscoveryParts(path string, cursor *evaluationCursor) error {
	if len(cursor.DiscoveryParts) == 0 {
		return nil
	}
	var data []byte
	for _, name := range cursor.DiscoveryParts {
		if filepath.Base(name) != name || !strings.HasPrefix(name, filepath.Base(path)+".discovery-") {
			return fmt.Errorf("invalid discovery checkpoint part")
		}
		var part []byte
		if err := localstate.Read(filepath.Join(filepath.Dir(path), name), &part); err != nil {
			return err
		}
		if len(part) > discoveryPartBytes {
			return fmt.Errorf("oversized discovery checkpoint part")
		}
		data = append(data, part...)
	}
	return strictjson.Decode(data, &cursor.Discovery)
}

func writeEvaluationCursor(path string, cursor evaluationCursor) error {
	data, err := json.Marshal(cursor.Discovery)
	if err != nil {
		return err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	prefix := filepath.Base(path) + ".discovery-" + hex.EncodeToString(nonce[:]) + "-"
	cursor.Discovery = nil
	cursor.DiscoveryParts = nil
	for start := 0; start < len(data); start += discoveryPartBytes {
		end := start + discoveryPartBytes
		if end > len(data) {
			end = len(data)
		}
		name := fmt.Sprintf("%s%d.json", prefix, len(cursor.DiscoveryParts))
		if err := localstate.Write(filepath.Join(filepath.Dir(path), name), data[start:end]); err != nil {
			return err
		}
		cursor.DiscoveryParts = append(cursor.DiscoveryParts, name)
	}
	if err := localstate.Write(path, cursor); err != nil {
		return err
	}
	// Under the same scheduling lock, remove only our derived obsolete parts,
	// including any abandoned before an interrupted manifest publication.
	keep := map[string]bool{}
	for _, name := range cursor.DiscoveryParts {
		keep[name] = true
	}
	names, err := filepath.Glob(path + ".discovery-*.json")
	if err != nil {
		return err
	}
	for _, name := range names {
		if !keep[filepath.Base(name)] {
			_ = os.Remove(name)
		}
	}
	return nil
}
