package schema

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"sort"
	"strings"
)

//go:embed json/*
var bundled embed.FS

type Entry struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
	Bytes  int    `json:"bytes"`
}

// Read returns the bytes of one bundled schema file by its listed name.
func Read(name string) ([]byte, error) {
	return bundled.ReadFile("json/" + name)
}

func List() ([]Entry, error) {
	paths, err := fs.Glob(bundled, "json/*")
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	entries := make([]Entry, 0, len(paths))
	for _, path := range paths {
		data, readErr := bundled.ReadFile(path)
		if readErr != nil {
			return nil, readErr
		}
		sum := sha256.Sum256(data)
		entries = append(entries, Entry{Name: strings.TrimPrefix(path, "json/"), Digest: "sha256:" + hex.EncodeToString(sum[:]), Bytes: len(data)})
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("no bundled schemas")
	}
	return entries, nil
}
