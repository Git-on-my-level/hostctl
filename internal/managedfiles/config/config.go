package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/strictjson"
)

const (
	SchemaVersion        = "1.0"
	MaxReferences        = 256
	MaxSourceBytes       = 4 * 1024 * 1024
	maxPrescriptionBytes = 16 << 20
)

type Authority struct {
	Kind string `json:"kind"`
	Root string `json:"root"`
}

type Source struct {
	Authority string `json:"authority"`
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	SHA256    string `json:"sha256"`
	MaxBytes  int64  `json:"max_bytes"`
}

// Target is either a symlink this class may create, or a root-owned copy it
// only verifies. A copy is installed by a privileged incumbent authority from
// the reviewed source; hostctl runs unprivileged and never writes it.
type Target struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	LinkStyle string `json:"link_style,omitempty"`
	Owner     string `json:"owner,omitempty"`
	Mode      string `json:"mode,omitempty"`
}

const (
	TargetSymlink       = "symlink"
	TargetRootOwnedCopy = "root_owned_copy"
)

// VerifyOnly reports whether the class may observe but never write the target.
func (t Target) VerifyOnly() bool { return t.Kind == TargetRootOwnedCopy }

// PermissionBits returns the prescribed permission bits of a copy target. It
// is meaningful only after validation.
func (t Target) PermissionBits() uint32 {
	value, _ := strconv.ParseUint(t.Mode, 8, 32)
	return uint32(value)
}

type Reference struct {
	Name        string `json:"-"`
	Source      Source `json:"source"`
	Target      Target `json:"target"`
	Expect      string `json:"expect"`
	Description string `json:"description"`
}

type Coverage struct {
	MinCurrent int `json:"min_current"`
}

type Config struct {
	SchemaVersion string               `json:"schema_version"`
	HostID        string               `json:"host_id"`
	ReviewedAt    string               `json:"reviewed_at"`
	ValidUntil    string               `json:"valid_until"`
	Authorities   map[string]Authority `json:"authorities"`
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
		return nil, path, &Error{Code: "managed_files_config_unreadable", Path: "/managed-files", Err: err}
	}
	config, err := Decode(data)
	if err != nil {
		return nil, path, err
	}
	if liveHostID == nil || config.HostID != *liveHostID {
		return nil, path, &Error{Code: "managed_files_config_host_mismatch", Path: "/host_id", Err: errors.New("prescription does not match the live host")}
	}
	validUntil, _ := time.Parse(time.RFC3339, config.ValidUntil)
	if !now.Before(validUntil) {
		return nil, path, &Error{Code: "managed_files_config_expired", Path: "/valid_until", Err: errors.New("prescription validity has expired")}
	}
	return config, path, nil
}

func Decode(data []byte) (*Config, error) {
	var out Config
	if err := strictjson.Decode(data, &out); err != nil {
		return nil, &Error{Code: "managed_files_config_invalid", Path: "$", Err: err}
	}
	reviewed, reviewedErr := time.Parse(time.RFC3339, out.ReviewedAt)
	validUntil, validErr := time.Parse(time.RFC3339, out.ValidUntil)
	if reviewedErr != nil || validErr != nil || !strings.HasSuffix(out.ReviewedAt, "Z") || !strings.HasSuffix(out.ValidUntil, "Z") || !validUntil.After(reviewed) {
		return nil, &Error{Code: "managed_files_config_time_invalid", Path: "/valid_until", Err: errors.New("reviewed_at and valid_until must be ordered UTC RFC 3339 timestamps")}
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

func ExpectedSourcePath(config *Config, reference Reference) string {
	return filepath.Join(config.Authorities[reference.Source.Authority].Root, filepath.FromSlash(reference.Source.Path))
}

func prescriptionFile(root string) (string, error) {
	if root == "" || !filepath.IsAbs(root) {
		return "", &Error{Code: "managed_files_config_source_invalid", Path: "/source", Err: errors.New("config source must be an absolute directory")}
	}
	path := filepath.Join(root, "managed-files", "managed-files.json")
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", &Error{Code: "managed_files_config_missing", Path: "/managed-files", Err: errors.New("config source has no managed-files/managed-files.json prescription")}
		}
		return "", &Error{Code: "managed_files_config_unreadable", Path: "/managed-files", Err: err}
	}
	if !info.Mode().IsRegular() {
		return "", &Error{Code: "managed_files_config_invalid", Path: "/managed-files", Err: errors.New("managed-files prescription is not a regular file")}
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
		return nil, errors.New("managed-files prescription is not a regular file")
	}
	if info.Size() > maxPrescriptionBytes {
		return nil, fmt.Errorf("managed-files prescription exceeds %d bytes", maxPrescriptionBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPrescriptionBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxPrescriptionBytes {
		return nil, fmt.Errorf("managed-files prescription exceeds %d bytes", maxPrescriptionBytes)
	}
	return data, nil
}

func validate(config *Config) error {
	if config.SchemaVersion != SchemaVersion {
		return configError("managed_files_config_schema_version", "/schema_version", fmt.Errorf("expected %s", SchemaVersion))
	}
	if config.HostID == "" || config.ReviewedAt == "" || config.ValidUntil == "" {
		return configError("managed_files_config_required", "$", errors.New("host_id, reviewed_at, and valid_until are required"))
	}
	if len(config.Authorities) == 0 || len(config.Authorities) > 32 {
		return configError("managed_files_config_authorities_invalid", "/authorities", errors.New("one to 32 authorities are required"))
	}
	roots := map[string]string{}
	authorityNames := make([]string, 0, len(config.Authorities))
	for name := range config.Authorities {
		authorityNames = append(authorityNames, name)
	}
	sort.Strings(authorityNames)
	for _, name := range authorityNames {
		authority := config.Authorities[name]
		path := "/authorities/" + name
		if !safeName(name) || authority.Kind != "directory" || !cleanAbsolute(authority.Root) {
			return configError("managed_files_config_authority_invalid", path, errors.New("authority requires a plain name, directory kind, and clean absolute root"))
		}
		if previous, exists := roots[authority.Root]; exists {
			return configError("managed_files_config_authority_duplicate", path+"/root", fmt.Errorf("root duplicates authority %s", previous))
		}
		roots[authority.Root] = name
	}
	if len(config.References) == 0 || len(config.References) > MaxReferences {
		return configError("managed_files_config_references_invalid", "/references", fmt.Errorf("one to %d references are required", MaxReferences))
	}
	if config.Coverage.MinCurrent < 1 || config.Coverage.MinCurrent > len(config.References) {
		return configError("managed_files_config_coverage_invalid", "/coverage/min_current", errors.New("min_current must be between one and the reference count"))
	}
	targets := map[string]string{}
	refNames := make([]string, 0, len(config.References))
	for name := range config.References {
		refNames = append(refNames, name)
	}
	sort.Strings(refNames)
	for _, name := range refNames {
		reference := config.References[name]
		path := "/references/" + name
		if !safeName(name) {
			return configError("managed_files_config_reference_invalid", path, errors.New("reference name must be a plain identifier"))
		}
		if _, exists := config.Authorities[reference.Source.Authority]; !exists || !safeRelative(reference.Source.Path) || reference.Source.Kind != "regular_file" || !validDigest(reference.Source.SHA256) || reference.Source.MaxBytes < 1 || reference.Source.MaxBytes > MaxSourceBytes {
			return configError("managed_files_config_source_invalid", path+"/source", fmt.Errorf("source authority, safe relative path, regular_file kind, SHA-256, and max_bytes up to %d are required", MaxSourceBytes))
		}
		if err := validateTarget(reference.Target, path+"/target"); err != nil {
			return err
		}
		if previous, exists := targets[reference.Target.Path]; exists {
			return configError("managed_files_config_target_duplicate", path+"/target/path", fmt.Errorf("target duplicates reference %s", previous))
		}
		targets[reference.Target.Path] = name
		if reference.Expect != "current" || strings.TrimSpace(reference.Description) == "" {
			return configError("managed_files_config_reference_invalid", path, errors.New("expect must be current and description is required"))
		}
	}
	return nil
}

func validateTarget(target Target, path string) error {
	if !cleanAbsolute(target.Path) || target.Path == "/" {
		return configError("managed_files_config_target_invalid", path+"/path", errors.New("target requires a clean absolute path"))
	}
	switch target.Kind {
	case TargetSymlink:
		if target.LinkStyle != "absolute" || target.Owner != "" || target.Mode != "" {
			return configError("managed_files_config_target_invalid", path, errors.New("symlink target requires absolute link style and takes no owner or mode"))
		}
	case TargetRootOwnedCopy:
		if target.LinkStyle != "" || target.Owner != "root" {
			return configError("managed_files_config_target_invalid", path, errors.New("root_owned_copy target requires owner root and takes no link style"))
		}
		if !validMode(target.Mode) {
			return configError("managed_files_config_target_mode_invalid", path+"/mode", errors.New("root_owned_copy mode must be four octal digits from 0000 through 0755 with no special bits and no group or world write"))
		}
	default:
		return configError("managed_files_config_target_invalid", path+"/kind", errors.New("target kind must be symlink or root_owned_copy"))
	}
	return nil
}

// validMode admits only plain permission bits. Group or world write on a file
// that root executes or reads would let an unprivileged writer change it, which
// is the hazard a root-owned copy exists to avoid; setuid, setgid and sticky
// bits are outside this class.
func validMode(value string) bool {
	if len(value) != 4 || value[0] != '0' {
		return false
	}
	for _, character := range value {
		if character < '0' || character > '7' {
			return false
		}
	}
	bits, err := strconv.ParseUint(value, 8, 32)
	return err == nil && bits&0o022 == 0
}

func configError(code, path string, err error) error { return &Error{Code: code, Path: path, Err: err} }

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

func cleanAbsolute(value string) bool {
	return value != "" && filepath.IsAbs(value) && filepath.Clean(value) == value && !strings.ContainsAny(value, "\x00\r\n\t")
}

func safeRelative(value string) bool {
	if value == "" || filepath.IsAbs(value) || strings.ContainsAny(value, "\x00\r\n\t\\") {
		return false
	}
	clean := filepath.Clean(filepath.FromSlash(value))
	if clean == "." || clean != filepath.FromSlash(value) {
		return false
	}
	for _, component := range strings.Split(value, "/") {
		if component == "" || component == "." || component == ".." {
			return false
		}
	}
	return true
}

func validDigest(value string) bool {
	if len(value) != len("sha256:")+64 || !strings.HasPrefix(value, "sha256:") {
		return false
	}
	for _, character := range value[len("sha256:"):] {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}
