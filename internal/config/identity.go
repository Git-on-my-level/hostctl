package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
)

// Class-independent metadata lives in host.json. Without it a class's own
// envelope is sufficient. Validators still validate the full class document.
func resolveClassIdentity(root, class string, identity contract.Config, live *string, now time.Time) Source {
	if class == "host" {
		if _, err := os.Lstat(filepath.Join(root, "host.json")); errors.Is(err, fs.ErrNotExist) {
			for _, extension := range []string{"json", "yaml", "yml"} {
				if _, err := os.Lstat(filepath.Join(root, "storage", "ephemeral."+extension)); err == nil {
					// Context historically uses the complete legacy storage
					// prescription when it is the only host identity.
					return Resolve(root, live, now)
				}
			}
		}
	}
	documents, err := identityDocuments(root)
	if err != nil {
		identity.State = "unavailable"
		identity.Diagnostics = []contract.ConfigDiagnostic{diagnostic("config_file_unreadable", err.Error(), "/source", nil)}
		return Source{Identity: identity}
	}
	selected := selectIdentityDocument(root, class, documents)
	if selected == "" {
		identity.Diagnostics = []contract.ConfigDiagnostic{diagnostic("config_identity_invalid", "config source has no host or class identity document", "/host_id", nil)}
		return Source{Identity: identity}
	}
	if class != "host" && isStorageIdentityDocument(root, selected) {
		// Preserve legacy storage validation when storage is the only available
		// identity, but never expose its typed document to another class.
		source := Resolve(root, live, now)
		source.Storage = nil
		return source
	}
	header, headerErr := readIdentityHeader(selected)
	var pathErr *fs.PathError
	if errors.As(headerErr, &pathErr) {
		identity.State = "unavailable"
		identity.Diagnostics = []contract.ConfigDiagnostic{diagnostic("config_file_unreadable", headerErr.Error(), "/source", nil)}
		return Source{Identity: identity}
	}
	if headerErr != nil || (filepath.Base(selected) == "host.json" && header.SchemaVersion != "1.0") {
		identity.Diagnostics = []contract.ConfigDiagnostic{diagnostic("config_identity_invalid", "host/class identity requires valid host_id and ordered UTC validity timestamps", "/host_id", nil)}
		return Source{Identity: identity}
	}
	reviewed, e1 := time.Parse(time.RFC3339, header.ReviewedAt)
	valid, e2 := time.Parse(time.RFC3339, header.ValidUntil)
	if header.HostID == "" || e1 != nil || e2 != nil || !valid.After(reviewed) || !strings.HasSuffix(header.ReviewedAt, "Z") || !strings.HasSuffix(header.ValidUntil, "Z") {
		identity.Diagnostics = []contract.ConfigDiagnostic{diagnostic("config_identity_invalid", "host/class identity requires valid host_id and ordered UTC validity timestamps", "/host_id", nil)}
		return Source{Identity: identity}
	}
	identity.HostID = &header.HostID
	identity.ReviewedAt = &header.ReviewedAt
	identity.ValidUntil = &header.ValidUntil
	switch {
	case live == nil || *live != header.HostID:
		identity.State = "host_mismatch"
		identity.Diagnostics = []contract.ConfigDiagnostic{diagnostic("config_host_mismatch", "prescription host_id does not match live host", "/host_id", header.HostID)}
	case identity.Clean != nil && !*identity.Clean:
		identity.State = "dirty"
		identity.Diagnostics = []contract.ConfigDiagnostic{diagnostic("config_source_dirty", "config source has uncommitted changes", "/clean", false)}
	case !now.Before(valid):
		identity.State = "stale"
		identity.Diagnostics = []contract.ConfigDiagnostic{diagnostic("config_expired", fmt.Sprintf("prescription expired at %s", header.ValidUntil), "/valid_until", header.ValidUntil)}
	default:
		identity.State = "ready"
	}
	return Source{Identity: identity}
}

func isStorageIdentityDocument(root, path string) bool {
	if filepath.Dir(path) != filepath.Join(root, "storage") {
		return false
	}
	base := filepath.Base(path)
	return base == "ephemeral.json" || base == "ephemeral.yaml" || base == "ephemeral.yml"
}

type identityHeader struct {
	HostID        string `json:"host_id"`
	ReviewedAt    string `json:"reviewed_at"`
	ValidUntil    string `json:"valid_until"`
	SchemaVersion string `json:"schema_version"`
}

func identityDocuments(root string) ([]string, error) {
	var paths []string
	for _, spec := range prescriptionFiles {
		paths = append(paths, spec.paths...)
	}
	var existing []string
	for _, relative := range paths {
		path := filepath.Join(root, relative)
		if _, err := os.Lstat(path); err == nil {
			existing = append(existing, path)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("inspect identity document %s: %w", relative, err)
		}
	}
	return existing, nil
}

func selectIdentityDocument(root, class string, documents []string) string {
	if class == "host" {
		for _, path := range documents {
			if filepath.Base(path) == "host.json" {
				return path
			}
		}
		return firstIdentityDocument(documents)
	}
	if _, err := os.Lstat(filepath.Join(root, "host.json")); err == nil {
		return filepath.Join(root, "host.json")
	}
	classPath := map[string]string{
		"secrets":       "secrets/secrets.json",
		"packages":      "packages/packages.json",
		"managed-files": "managed-files/managed-files.json",
		"services":      "services/services.json",
		"workspace":     "workspace/workspace.json",
	}[class]
	if classPath != "" {
		candidate := filepath.Join(root, classPath)
		for _, path := range documents {
			if path == candidate {
				return path
			}
		}
	}
	return firstIdentityDocument(documents)
}

func firstIdentityDocument(documents []string) string {
	if len(documents) == 0 {
		return ""
	}
	return documents[0]
}

func readIdentityHeader(path string) (identityHeader, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return identityHeader{}, err
	}
	var header identityHeader
	if filepath.Base(path) == "host.json" {
		if err := rejectDuplicateJSONKeys(data); err != nil {
			return identityHeader{}, err
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&header); err != nil {
			return identityHeader{}, err
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return identityHeader{}, fmt.Errorf("trailing identity data")
		}
		return header, nil
	}
	if firstNonSpace(data) != '{' {
		value, err := parseYAML(data)
		if err != nil {
			return identityHeader{}, err
		}
		data, err = json.Marshal(value)
		if err != nil {
			return identityHeader{}, err
		}
	} else if err := rejectDuplicateJSONKeys(data); err != nil {
		return identityHeader{}, err
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return identityHeader{}, err
	}
	return header, nil
}
