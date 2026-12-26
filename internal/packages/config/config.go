package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/strictjson"
)

const (
	SchemaVersion        = "1.0"
	maxPrescriptionBytes = 16 << 20
)

type Authority struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type Reference struct {
	Name        string    `json:"-"`
	Authority   Authority `json:"authority"`
	Expect      string    `json:"expect"`
	Description string    `json:"description"`
}

type Coverage struct {
	MinPresent int `json:"min_present"`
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
	Code string
	Path string
	Err  error
}

func (e *Error) Error() string { return fmt.Sprintf("%s at %s: %v", e.Code, e.Path, e.Err) }
func (e *Error) Unwrap() error { return e.Err }

func Load(root string, liveHostID *string, now time.Time) (*Config, string, error) {
	path, err := prescriptionFile(root)
	if err != nil {
		return nil, "", err
	}
	data, err := readPrescriptionFile(path)
	if err != nil {
		return nil, path, &Error{Code: "packages_config_unreadable", Path: "/packages", Err: err}
	}
	config, err := Decode(data)
	if err != nil {
		return nil, path, err
	}
	if liveHostID == nil || config.HostID != *liveHostID {
		return nil, path, &Error{Code: "packages_config_host_mismatch", Path: "/host_id", Err: errors.New("prescription does not match the live host")}
	}
	validUntil, _ := time.Parse(time.RFC3339, config.ValidUntil)
	if !now.Before(validUntil) {
		return nil, path, &Error{Code: "packages_config_expired", Path: "/valid_until", Err: errors.New("prescription validity has expired")}
	}
	return config, path, nil
}

func Decode(data []byte) (*Config, error) {
	var out Config
	if err := strictjson.Decode(data, &out); err != nil {
		return nil, &Error{Code: "packages_config_invalid", Path: "$", Err: err}
	}
	reviewed, reviewedErr := time.Parse(time.RFC3339, out.ReviewedAt)
	validUntil, validErr := time.Parse(time.RFC3339, out.ValidUntil)
	if reviewedErr != nil || validErr != nil || !strings.HasSuffix(out.ReviewedAt, "Z") || !strings.HasSuffix(out.ValidUntil, "Z") || !validUntil.After(reviewed) {
		return nil, &Error{Code: "packages_config_time_invalid", Path: "/valid_until", Err: errors.New("reviewed_at and valid_until must be ordered UTC RFC 3339 timestamps")}
	}
	if err := validate(&out); err != nil {
		return nil, err
	}
	for name, reference := range out.References {
		reference.Name = name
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
	references := make([]Reference, 0, len(names))
	for _, name := range names {
		references = append(references, config.References[name])
	}
	return references
}

func prescriptionFile(root string) (string, error) {
	if root == "" || !filepath.IsAbs(root) {
		return "", &Error{Code: "packages_config_source_invalid", Path: "/source", Err: errors.New("config source must be an absolute directory")}
	}
	path := filepath.Join(root, "packages", "packages.json")
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", &Error{Code: "packages_config_missing", Path: "/packages", Err: errors.New("config source has no packages/packages.json prescription")}
		}
		return "", &Error{Code: "packages_config_unreadable", Path: "/packages", Err: err}
	}
	if !info.Mode().IsRegular() {
		return "", &Error{Code: "packages_config_invalid", Path: "/packages", Err: errors.New("packages prescription is not a regular file")}
	}
	return path, nil
}

func readPrescriptionFile(path string) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("packages prescription is not a regular file")
	}
	if info.Size() > maxPrescriptionBytes {
		return nil, fmt.Errorf("packages prescription exceeds %d bytes", maxPrescriptionBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPrescriptionBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxPrescriptionBytes {
		return nil, fmt.Errorf("packages prescription exceeds %d bytes", maxPrescriptionBytes)
	}
	return data, nil
}

func validate(config *Config) error {
	if config.SchemaVersion != SchemaVersion {
		return &Error{Code: "packages_config_schema_version", Path: "/schema_version", Err: fmt.Errorf("expected %s", SchemaVersion)}
	}
	if config.HostID == "" || config.ReviewedAt == "" || config.ValidUntil == "" {
		return &Error{Code: "packages_config_required", Path: "$", Err: errors.New("host_id, reviewed_at, and valid_until are required")}
	}
	if config.Manager != "homebrew" && config.Manager != "dpkg" {
		return &Error{Code: "packages_config_manager_invalid", Path: "/manager", Err: errors.New("manager must be homebrew or dpkg")}
	}
	if len(config.References) == 0 {
		return &Error{Code: "packages_config_references_empty", Path: "/references", Err: errors.New("at least one reference is required")}
	}
	if config.Coverage.MinPresent < 1 || config.Coverage.MinPresent > len(config.References) {
		return &Error{Code: "packages_config_coverage_invalid", Path: "/coverage/min_present", Err: errors.New("min_present must be between one and the reference count")}
	}
	identities := map[string]string{}
	names := make([]string, 0, len(config.References))
	for name := range config.References {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		reference := config.References[name]
		path := "/references/" + name
		if !safeName(name) {
			return &Error{Code: "packages_config_reference_invalid", Path: path, Err: errors.New("reference name must be a plain identifier")}
		}
		if reference.Authority.Name == "" || strings.ContainsAny(reference.Authority.Name, "\x00\r\n\t") {
			return &Error{Code: "packages_config_authority_invalid", Path: path + "/authority/name", Err: errors.New("authority name must be one non-empty field")}
		}
		if config.Manager == "homebrew" && reference.Authority.Kind != "formula" && reference.Authority.Kind != "cask" {
			return &Error{Code: "packages_config_authority_invalid", Path: path + "/authority/kind", Err: errors.New("homebrew references require formula or cask")}
		}
		if config.Manager == "dpkg" && reference.Authority.Kind != "deb" {
			return &Error{Code: "packages_config_authority_invalid", Path: path + "/authority/kind", Err: errors.New("dpkg references require deb")}
		}
		if reference.Expect != "present" && reference.Expect != "catalog_current" {
			return &Error{Code: "packages_config_expect_invalid", Path: path + "/expect", Err: errors.New("expect must be present or catalog_current")}
		}
		if strings.TrimSpace(reference.Description) == "" {
			return &Error{Code: "packages_config_description_invalid", Path: path + "/description", Err: errors.New("description is required")}
		}
		identity := reference.Authority.Kind + "\x00" + reference.Authority.Name
		if previous, exists := identities[identity]; exists {
			return &Error{Code: "packages_config_authority_duplicate", Path: path + "/authority", Err: fmt.Errorf("authority identity duplicates reference %s", previous)}
		}
		identities[identity] = name
	}
	return nil
}

func safeName(value string) bool {
	if value == "" || value == "." || value == ".." {
		return false
	}
	for _, character := range value {
		if (character < 'a' || character > 'z') && (character < 'A' || character > 'Z') && (character < '0' || character > '9') && character != '-' && character != '_' && character != '.' {
			return false
		}
	}
	return true
}
