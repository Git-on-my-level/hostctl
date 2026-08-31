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
	"sort"
	"strings"
	"time"
)

const SchemaVersion = "1.0"

type Authority struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Domain string `json:"domain,omitempty"`
}

type Reference struct {
	Name        string    `json:"-"`
	Authority   Authority `json:"authority"`
	Expect      string    `json:"expect"`
	Description string    `json:"description"`
}

type Coverage struct {
	MinSatisfied int `json:"min_satisfied"`
}

type Config struct {
	SchemaVersion string               `json:"schema_version"`
	HostID        string               `json:"host_id"`
	ReviewedAt    string               `json:"reviewed_at"`
	ValidUntil    string               `json:"valid_until"`
	Manager       string               `json:"manager"`
	References    map[string]Reference `json:"references"`
	Coverage      Coverage             `json:"coverage"`
}

type Error struct {
	Code, Path string
	Err        error
}

func (e *Error) Error() string { return fmt.Sprintf("%s at %s: %v", e.Code, e.Path, e.Err) }
func (e *Error) Unwrap() error { return e.Err }

func Load(root string, liveHostID *string, now time.Time) (*Config, string, error) {
	path, err := prescriptionFile(root)
	if err != nil {
		return nil, "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, path, &Error{Code: "services_config_unreadable", Path: "/services", Err: err}
	}
	config, err := Decode(data)
	if err != nil {
		return nil, path, err
	}
	if liveHostID == nil || config.HostID != *liveHostID {
		return nil, path, &Error{Code: "services_config_host_mismatch", Path: "/host_id", Err: errors.New("prescription does not match the live host")}
	}
	reviewed, reviewedErr := time.Parse(time.RFC3339, config.ReviewedAt)
	validUntil, validErr := time.Parse(time.RFC3339, config.ValidUntil)
	if reviewedErr != nil || validErr != nil || !strings.HasSuffix(config.ReviewedAt, "Z") || !strings.HasSuffix(config.ValidUntil, "Z") || !validUntil.After(reviewed) {
		return nil, path, &Error{Code: "services_config_time_invalid", Path: "/valid_until", Err: errors.New("reviewed_at and valid_until must be ordered UTC RFC 3339 timestamps")}
	}
	if !now.Before(validUntil) {
		return nil, path, &Error{Code: "services_config_expired", Path: "/valid_until", Err: errors.New("prescription validity has expired")}
	}
	return config, path, nil
}

func Decode(data []byte) (*Config, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var out Config
	if err := decoder.Decode(&out); err != nil {
		return nil, &Error{Code: "services_config_invalid", Path: "$", Err: err}
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, &Error{Code: "services_config_invalid", Path: "$", Err: errors.New("multiple JSON documents")}
	}
	if err := validate(&out); err != nil {
		return nil, err
	}
	for name, reference := range out.References {
		reference.Name = name
		// Prescriptions recorded before exact launchd namespace selection was
		// introduced queried the graphical domain. Preserve those bytes while
		// making every decoded reference exact for the adapter.
		if out.Manager == "launchd_user" && reference.Authority.Domain == "" {
			reference.Authority.Domain = "gui"
		}
		out.References[name] = reference
	}
	return &out, nil
}

func SortedReferences(config *Config) []Reference {
	names := make([]string, 0, len(config.References))
	for name := range config.References {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]Reference, 0, len(names))
	for _, name := range names {
		out = append(out, config.References[name])
	}
	return out
}

func prescriptionFile(root string) (string, error) {
	if root == "" || !filepath.IsAbs(root) {
		return "", &Error{Code: "services_config_source_invalid", Path: "/source", Err: errors.New("config source must be an absolute directory")}
	}
	path := filepath.Join(root, "services", "services.json")
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", &Error{Code: "services_config_missing", Path: "/services", Err: errors.New("config source has no services/services.json prescription")}
		}
		return "", &Error{Code: "services_config_unreadable", Path: "/services", Err: err}
	}
	if !info.Mode().IsRegular() {
		return "", &Error{Code: "services_config_invalid", Path: "/services", Err: errors.New("services prescription is not a regular file")}
	}
	return path, nil
}

func validate(config *Config) error {
	if config.SchemaVersion != SchemaVersion {
		return &Error{Code: "services_config_schema_version", Path: "/schema_version", Err: fmt.Errorf("expected %s", SchemaVersion)}
	}
	if config.HostID == "" || config.ReviewedAt == "" || config.ValidUntil == "" {
		return &Error{Code: "services_config_required", Path: "$", Err: errors.New("host_id, reviewed_at, and valid_until are required")}
	}
	if config.Manager != "launchd_user" && config.Manager != "systemd_user" {
		return &Error{Code: "services_config_manager_invalid", Path: "/manager", Err: errors.New("manager must be launchd_user or systemd_user")}
	}
	if len(config.References) == 0 {
		return &Error{Code: "services_config_references_empty", Path: "/references", Err: errors.New("at least one reference is required")}
	}
	if config.Coverage.MinSatisfied < 1 || config.Coverage.MinSatisfied > len(config.References) {
		return &Error{Code: "services_config_coverage_invalid", Path: "/coverage/min_satisfied", Err: errors.New("min_satisfied must be between one and the reference count")}
	}
	units := map[string]string{}
	for name, reference := range config.References {
		path := "/references/" + name
		if !safeName(name) {
			return &Error{Code: "services_config_reference_invalid", Path: path, Err: errors.New("reference name must be a plain identifier")}
		}
		if !safeUnit(reference.Authority.Name) {
			return &Error{Code: "services_config_authority_invalid", Path: path + "/authority/name", Err: errors.New("authority name must be one safe unit label")}
		}
		if config.Manager == "launchd_user" && reference.Authority.Kind != "agent" {
			return &Error{Code: "services_config_authority_invalid", Path: path + "/authority/kind", Err: errors.New("launchd_user references require kind agent")}
		}
		if config.Manager == "launchd_user" && reference.Authority.Domain != "" && reference.Authority.Domain != "gui" && reference.Authority.Domain != "user" {
			return &Error{Code: "services_config_authority_invalid", Path: path + "/authority/domain", Err: errors.New("launchd_user authority domain must be gui or user")}
		}
		if config.Manager == "systemd_user" && reference.Authority.Kind != "service" {
			return &Error{Code: "services_config_authority_invalid", Path: path + "/authority/kind", Err: errors.New("systemd_user references require kind service")}
		}
		if config.Manager == "systemd_user" && reference.Authority.Domain != "" {
			return &Error{Code: "services_config_authority_invalid", Path: path + "/authority/domain", Err: errors.New("systemd_user references do not select a launchd domain")}
		}
		if reference.Expect != "loaded" && reference.Expect != "running" {
			return &Error{Code: "services_config_expect_invalid", Path: path + "/expect", Err: errors.New("expect must be loaded or running")}
		}
		if strings.TrimSpace(reference.Description) == "" {
			return &Error{Code: "services_config_description_invalid", Path: path + "/description", Err: errors.New("description is required")}
		}
		authorityIdentity := reference.Authority.Name
		if config.Manager == "launchd_user" {
			domain := reference.Authority.Domain
			if domain == "" {
				domain = "gui"
			}
			authorityIdentity = domain + "\x00" + reference.Authority.Name
		}
		if prior, ok := units[authorityIdentity]; ok {
			return &Error{Code: "services_config_authority_duplicate", Path: path + "/authority", Err: fmt.Errorf("authority identity duplicates reference %s", prior)}
		}
		units[authorityIdentity] = name
	}
	return nil
}

func safeName(value string) bool {
	if value == "" || value == "." || value == ".." {
		return false
	}
	for _, c := range value {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func safeUnit(value string) bool {
	if !safeName(value) || len(value) > 255 || strings.HasPrefix(value, ".") || strings.HasSuffix(value, ".") || strings.Contains(value, "..") {
		return false
	}
	return true
}
