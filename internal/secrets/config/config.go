package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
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

type Audit struct {
	RecordAccesses bool `json:"record_accesses"`
}

type Item struct {
	Service string `json:"service,omitempty"`
	Account string `json:"account,omitempty"`
	Path    string `json:"path,omitempty"`
}

type Expect struct {
	MinLength int `json:"min_length,omitempty"`
}

type Reference struct {
	Name         string         `json:"-"`
	CreatePolicy string         `json:"create_policy,omitempty"`
	Backing      string         `json:"backing"`
	Item         Item           `json:"item"`
	Expect       Expect         `json:"expect"`
	Receipt      string         `json:"receipt"`
	Verify       string         `json:"verify"`
	Require      map[string]any `json:"require"`
	Description  string         `json:"description"`
}

type Coverage struct {
	MinPresent int `json:"min_present"`
}

type Config struct {
	SchemaVersion string               `json:"schema_version"`
	HostID        string               `json:"host_id"`
	ReviewedAt    string               `json:"reviewed_at"`
	ValidUntil    string               `json:"valid_until"`
	Audit         Audit                `json:"audit"`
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
		return nil, path, &Error{Code: "secrets_config_unreadable", Path: "/secrets", Err: err}
	}
	config, err := Decode(data)
	if err != nil {
		return nil, path, err
	}
	if liveHostID == nil || config.HostID != *liveHostID {
		return nil, path, &Error{Code: "secrets_config_host_mismatch", Path: "/host_id", Err: errors.New("prescription does not match the live host")}
	}
	validUntil, _ := time.Parse(time.RFC3339, config.ValidUntil)
	if !now.Before(validUntil) {
		return nil, path, &Error{Code: "secrets_config_expired", Path: "/valid_until", Err: errors.New("prescription validity has expired")}
	}
	return config, path, nil
}

// DecodeDocument validates prescription bytes without resolving a native account.
func DecodeDocument(data []byte) (*Config, error) {
	var out Config
	if err := strictjson.Decode(data, &out); err != nil {
		return nil, &Error{Code: "secrets_config_invalid", Path: "$", Err: err}
	}
	reviewed, reviewedErr := time.Parse(time.RFC3339, out.ReviewedAt)
	validUntil, validErr := time.Parse(time.RFC3339, out.ValidUntil)
	if reviewedErr != nil || validErr != nil || !strings.HasSuffix(out.ReviewedAt, "Z") || !strings.HasSuffix(out.ValidUntil, "Z") || !validUntil.After(reviewed) {
		return nil, &Error{Code: "secrets_config_time_invalid", Path: "/valid_until", Err: errors.New("reviewed_at and valid_until must be ordered UTC RFC 3339 timestamps")}
	}
	if err := validate(&out); err != nil {
		return nil, err
	}
	for name, ref := range out.References {
		ref.Name = name
		out.References[name] = ref
	}
	return &out, nil
}

func Decode(data []byte) (*Config, error) {
	out, err := DecodeDocument(data)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(out.References))
	for name := range out.References {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		ref := out.References[name]
		if ref.Item.Account == "current_user" {
			current, err := user.Current()
			if err != nil || current.Username == "" {
				return nil, &Error{Code: "secrets_config_account_unavailable", Path: "/references/" + name + "/item/account", Err: errors.New("current account could not be resolved")}
			}
			ref.Item.Account = current.Username
		}
		out.References[name] = ref
	}
	return out, nil
}

func SortedReferences(config *Config) []Reference {
	names := make([]string, 0, len(config.References))
	for name := range config.References {
		names = append(names, name)
	}
	sort.Strings(names)
	refs := make([]Reference, 0, len(names))
	for _, name := range names {
		refs = append(refs, config.References[name])
	}
	return refs
}

func prescriptionFile(root string) (string, error) {
	if root == "" || !filepath.IsAbs(root) {
		return "", &Error{Code: "secrets_config_source_invalid", Path: "/source", Err: errors.New("config source must be an absolute directory")}
	}
	path := filepath.Join(root, "secrets", "secrets.json")
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", &Error{Code: "secrets_config_missing", Path: "/secrets", Err: errors.New("config source has no secrets/secrets.json prescription")}
		}
		return "", &Error{Code: "secrets_config_unreadable", Path: "/secrets", Err: err}
	}
	if !info.Mode().IsRegular() {
		return "", &Error{Code: "secrets_config_invalid", Path: "/secrets", Err: errors.New("secrets prescription is not a regular file")}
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
		return nil, errors.New("secrets prescription is not a regular file")
	}
	if info.Size() > maxPrescriptionBytes {
		return nil, fmt.Errorf("secrets prescription exceeds %d bytes", maxPrescriptionBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPrescriptionBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxPrescriptionBytes {
		return nil, fmt.Errorf("secrets prescription exceeds %d bytes", maxPrescriptionBytes)
	}
	return data, nil
}

func validate(config *Config) error {
	if config.SchemaVersion != SchemaVersion {
		return &Error{Code: "secrets_config_schema_version", Path: "/schema_version", Err: fmt.Errorf("expected %s", SchemaVersion)}
	}
	if config.HostID == "" || config.ReviewedAt == "" || config.ValidUntil == "" {
		return &Error{Code: "secrets_config_required", Path: "$", Err: errors.New("host_id, reviewed_at, and valid_until are required")}
	}
	if !config.Audit.RecordAccesses {
		return &Error{Code: "secrets_config_audit_required", Path: "/audit/record_accesses", Err: errors.New("access recording must be enabled")}
	}
	if len(config.References) == 0 {
		return &Error{Code: "secrets_config_references_empty", Path: "/references", Err: errors.New("at least one reference is required")}
	}
	if config.Coverage.MinPresent < 1 || config.Coverage.MinPresent > len(config.References) {
		return &Error{Code: "secrets_config_coverage_invalid", Path: "/coverage/min_present", Err: errors.New("min_present must be between one and the reference count")}
	}
	names := make([]string, 0, len(config.References))
	for name := range config.References {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		ref := config.References[name]
		path := "/references/" + name
		if !safeName(name) {
			return &Error{Code: "secrets_config_reference_invalid", Path: path, Err: errors.New("reference name must be a plain identifier")}
		}
		if ref.CreatePolicy != "" && ref.CreatePolicy != "attended" && ref.CreatePolicy != "unattended_if_absent" {
			return &Error{Code: "secrets_config_item_invalid", Path: path + "/create_policy", Err: errors.New("create_policy must be attended or unattended_if_absent")}
		}
		if ref.CreatePolicy == "unattended_if_absent" && ref.Backing == "os_keychain" {
			return &Error{Code: "secrets_config_item_invalid", Path: path + "/create_policy", Err: errors.New("unattended creation is supported only by file and hardware_sealed stores")}
		}
		switch ref.Backing {
		case "os_keychain":
			if ref.Item.Service == "" || ref.Item.Account == "" || ref.Item.Path != "" {
				return &Error{Code: "secrets_config_item_invalid", Path: path + "/item", Err: errors.New("os_keychain requires service and account only")}
			}
		case "file", "hardware_sealed":
			if !filepath.IsAbs(ref.Item.Path) || ref.Item.Service != "" || ref.Item.Account != "" {
				return &Error{Code: "secrets_config_item_invalid", Path: path + "/item", Err: errors.New("file and hardware_sealed require one absolute path")}
			}
		default:
			return &Error{Code: "secrets_config_backing_invalid", Path: path + "/backing", Err: errors.New("backing is not os_keychain, file, or hardware_sealed")}
		}
		if ref.Expect.MinLength < 0 {
			return &Error{Code: "secrets_config_expect_invalid", Path: path + "/expect/min_length", Err: errors.New("min_length cannot be negative")}
		}
		if ref.Receipt != "none" && ref.Receipt != "length_only" && ref.Receipt != "salted_digest" {
			return &Error{Code: "secrets_config_receipt_invalid", Path: path + "/receipt", Err: errors.New("receipt must be none, length_only, or salted_digest")}
		}
		if ref.Verify != "never" && ref.Verify != "non_interactive" {
			return &Error{Code: "secrets_config_verify_invalid", Path: path + "/verify", Err: errors.New("verify must be never or non_interactive")}
		}
		requireKeys := make([]string, 0, len(ref.Require))
		for key := range ref.Require {
			requireKeys = append(requireKeys, key)
		}
		sort.Strings(requireKeys)
		for _, key := range requireKeys {
			if key != "hardware_backed" && key != "encrypted_at_rest" && key != "access_control" {
				return &Error{Code: "secrets_config_requirement_invalid", Path: path + "/require/" + key, Err: errors.New("unknown assurance requirement")}
			}
		}
	}
	return nil
}

func safeName(value string) bool {
	if value == "" || value == "." || value == ".." {
		return false
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.' {
			return false
		}
	}
	return true
}
