package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hostctl/internal/contract"
)

// Class-independent metadata lives in host.json. Without it a class's own
// envelope is sufficient. Validators still validate the full class document.
func resolveClassIdentity(root, class string, identity contract.Config, live *string, now time.Time) Source {
	paths := map[string]string{"secrets": "secrets/secrets.json", "packages": "packages/packages.json", "managed-files": "managed-files/managed-files.json", "services": "services/services.json", "workspace": "workspace/workspace.json"}
	selected, ok := paths[class]
	if class == "host" {
		if _, err := os.Lstat(filepath.Join(root, "host.json")); err == nil {
			selected = "host.json"
			ok = true
		} else {
			// Prefer the established storage identity when available; otherwise use
			// a deterministic class envelope, each class still validates on admission.
			for _, ext := range []string{"json", "yaml", "yml"} {
				if _, err := os.Lstat(filepath.Join(root, "storage", "ephemeral."+ext)); err == nil {
					return Resolve(root, live, now)
				}
			}
			for _, key := range []string{"secrets", "workspace", "packages", "managed-files", "services"} {
				if _, err := os.Lstat(filepath.Join(root, paths[key])); err == nil {
					selected = paths[key]
					ok = true
					break
				}
			}
		}
	}
	if !ok {
		return Source{Identity: identity}
	}
	path := filepath.Join(root, "host.json")
	_, err := os.Lstat(path)
	if os.IsNotExist(err) {
		path = filepath.Join(root, selected)
	}
	data, err := os.ReadFile(path)
	// Backwards compatibility for a host which has not prescribed this class:
	// resolve its legacy storage identity, then let its class loader report absent.
	if os.IsNotExist(err) {
		return Resolve(root, live, now)
	}
	var header struct {
		HostID        string `json:"host_id"`
		ReviewedAt    string `json:"reviewed_at"`
		ValidUntil    string `json:"valid_until"`
		SchemaVersion string `json:"schema_version"`
	}
	if err == nil {
		err = rejectDuplicateJSONKeys(data)
	}
	if err == nil {
		if filepath.Base(path) == "host.json" {
			decoder := json.NewDecoder(bytes.NewReader(data))
			decoder.DisallowUnknownFields()
			err = decoder.Decode(&header)
			if err == nil && decoder.Decode(new(any)) != io.EOF {
				err = fmt.Errorf("trailing identity data")
			}
		} else {
			err = json.Unmarshal(data, &header)
		}
	}
	reviewed, e1 := time.Parse(time.RFC3339, header.ReviewedAt)
	valid, e2 := time.Parse(time.RFC3339, header.ValidUntil)
	if err != nil || header.HostID == "" || e1 != nil || e2 != nil || !valid.After(reviewed) || !strings.HasSuffix(header.ReviewedAt, "Z") || !strings.HasSuffix(header.ValidUntil, "Z") {
		identity.Diagnostics = []contract.ConfigDiagnostic{diagnostic("config_identity_invalid", "host/class identity requires valid host_id and ordered UTC validity timestamps", "/host_id", nil)}
		return Source{Identity: identity}
	}
	if filepath.Base(path) == "host.json" && header.SchemaVersion != "1.0" {
		identity.Diagnostics = []contract.ConfigDiagnostic{diagnostic("config_identity_invalid", "unsupported host identity schema", "/schema_version", nil)}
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
