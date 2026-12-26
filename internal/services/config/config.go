package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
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
	maxPrescriptionBytes = 16 << 20
)

type Authority struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Domain string `json:"domain,omitempty"`
}

type Reference struct {
	Name        string       `json:"-"`
	Authority   Authority    `json:"authority"`
	Expect      string       `json:"expect"`
	Description string       `json:"description"`
	Diagnostics *Diagnostics `json:"diagnostics,omitempty"`
	Readiness   *Readiness   `json:"readiness,omitempty"`
	Orientation *Orientation `json:"orientation,omitempty"`
}

// Readiness names an application-owned receipt. It is evidence, not a second
// desired-state store and not an executable hook.
type Readiness struct {
	ReceiptPath           string `json:"receipt_path"`
	MaxAgeSeconds         int    `json:"max_age_seconds"`
	ExpectedApplicationID string `json:"expected_application_id,omitempty"`
	ExpectedRevision      string `json:"expected_revision,omitempty"`
}

// Orientation names non-secret files the operator can open. Hostctl does not
// execute them.
type Orientation struct {
	Files []OrientationFile `json:"files"`
}

type OrientationFile struct {
	Role string `json:"role"`
	Path string `json:"path"`
}

// Diagnostics is an optional, read-only assertion against evidence exposed by
// the retained service authority. Identity and version are values returned by
// the service's local health document; hostctl never executes the service or
// sends credentials to it. ProcessType is a macOS launchd plist expectation.
type Diagnostics struct {
	ExpectedIdentity    string  `json:"expected_identity,omitempty"`
	ExpectedVersion     string  `json:"expected_version,omitempty"`
	ExpectedProcessType string  `json:"expected_process_type,omitempty"`
	Health              *Health `json:"health,omitempty"`
}

type Health struct {
	URL            string `json:"url"`
	ExpectedStatus int    `json:"expected_status,omitempty"`
	IdentityField  string `json:"identity_field,omitempty"`
	VersionField   string `json:"version_field,omitempty"`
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
	data, err := readPrescriptionFile(path)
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
	validUntil, _ := time.Parse(time.RFC3339, config.ValidUntil)
	if !now.Before(validUntil) {
		return nil, path, &Error{Code: "services_config_expired", Path: "/valid_until", Err: errors.New("prescription validity has expired")}
	}
	return config, path, nil
}

func Decode(data []byte) (*Config, error) {
	var out Config
	if err := strictjson.Decode(data, &out); err != nil {
		return nil, &Error{Code: "services_config_invalid", Path: "$", Err: err}
	}
	reviewed, reviewedErr := time.Parse(time.RFC3339, out.ReviewedAt)
	validUntil, validErr := time.Parse(time.RFC3339, out.ValidUntil)
	if reviewedErr != nil || validErr != nil || !strings.HasSuffix(out.ReviewedAt, "Z") || !strings.HasSuffix(out.ValidUntil, "Z") || !validUntil.After(reviewed) {
		return nil, &Error{Code: "services_config_time_invalid", Path: "/valid_until", Err: errors.New("reviewed_at and valid_until must be ordered UTC RFC 3339 timestamps")}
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
		return nil, errors.New("services prescription is not a regular file")
	}
	if info.Size() > maxPrescriptionBytes {
		return nil, fmt.Errorf("services prescription exceeds %d bytes", maxPrescriptionBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPrescriptionBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxPrescriptionBytes {
		return nil, fmt.Errorf("services prescription exceeds %d bytes", maxPrescriptionBytes)
	}
	return data, nil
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
	names := make([]string, 0, len(config.References))
	for name := range config.References {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		reference := config.References[name]
		path := "/references/" + name
		if !safeName(name) {
			return &Error{Code: "services_config_reference_invalid", Path: path, Err: errors.New("reference name must be a plain identifier")}
		}
		if !safeUnit(reference.Authority.Name) {
			return &Error{Code: "services_config_authority_invalid", Path: path + "/authority/name", Err: errors.New("authority name must be one safe unit label")}
		}
		if err := validateAuthority(config.Manager, reference.Authority, path+"/authority"); err != nil {
			return err
		}
		if reference.Expect != "loaded" && reference.Expect != "running" {
			return &Error{Code: "services_config_expect_invalid", Path: path + "/expect", Err: errors.New("expect must be loaded or running")}
		}
		if strings.TrimSpace(reference.Description) == "" {
			return &Error{Code: "services_config_description_invalid", Path: path + "/description", Err: errors.New("description is required")}
		}
		if err := validateDiagnostics(reference.Diagnostics, config.Manager, path+"/diagnostics"); err != nil {
			return err
		}
		if err := validateReadiness(reference.Readiness, path+"/readiness"); err != nil {
			return err
		}
		if err := validateOrientation(reference.Orientation, path+"/orientation"); err != nil {
			return err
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

// validateAuthority admits exactly one launchd namespace per kind. A user
// agent lives in the gui or user domain; a daemon lives only in the system
// domain, where an unprivileged caller may read its state but never change it.
// Kind and domain must agree so that a reviewer can tell from the prescription
// alone which supervisor namespace, and which privilege, the reference names.
func validateAuthority(manager string, authority Authority, path string) error {
	switch manager {
	case "launchd_user":
		switch authority.Kind {
		case "agent":
			if authority.Domain != "" && authority.Domain != "gui" && authority.Domain != "user" {
				return &Error{Code: "services_config_authority_invalid", Path: path + "/domain", Err: errors.New("launchd agent authority domain must be gui or user")}
			}
		case "daemon":
			if authority.Domain != "system" {
				return &Error{Code: "services_config_authority_invalid", Path: path + "/domain", Err: errors.New("launchd daemon authority requires the explicit system domain")}
			}
		default:
			return &Error{Code: "services_config_authority_invalid", Path: path + "/kind", Err: errors.New("launchd_user references require kind agent or daemon")}
		}
	case "systemd_user":
		if authority.Kind != "service" {
			return &Error{Code: "services_config_authority_invalid", Path: path + "/kind", Err: errors.New("systemd_user references require kind service")}
		}
		if authority.Domain != "" {
			return &Error{Code: "services_config_authority_invalid", Path: path + "/domain", Err: errors.New("systemd_user references do not select a domain; system-manager observation is not supported by this adapter")}
		}
	}
	return nil
}

func validateDiagnostics(diagnostics *Diagnostics, manager, path string) error {
	if diagnostics == nil {
		return nil
	}
	if diagnostics.ExpectedIdentity == "" && diagnostics.ExpectedVersion == "" && diagnostics.ExpectedProcessType == "" && diagnostics.Health == nil {
		return &Error{Code: "services_config_diagnostics_empty", Path: path, Err: errors.New("diagnostics must contain an expectation or health URL")}
	}
	for _, pair := range [][2]string{
		{"expected_identity", diagnostics.ExpectedIdentity},
		{"expected_version", diagnostics.ExpectedVersion},
	} {
		if pair[1] != "" && !diagnosticToken(pair[1]) {
			return &Error{Code: "services_config_diagnostic_value_invalid", Path: path + "/" + pair[0], Err: errors.New("diagnostic value must be non-empty, at most 128 characters, and contain no control characters")}
		}
	}
	if diagnostics.ExpectedProcessType != "" {
		if manager != "launchd_user" {
			return &Error{Code: "services_config_diagnostic_scheduler_invalid", Path: path + "/expected_process_type", Err: errors.New("expected_process_type is supported only for launchd_user")}
		}
		switch diagnostics.ExpectedProcessType {
		case "Background", "Interactive", "Adaptive", "Standard":
		default:
			return &Error{Code: "services_config_diagnostic_scheduler_invalid", Path: path + "/expected_process_type", Err: errors.New("expected_process_type must be Background, Interactive, Adaptive, or Standard")}
		}
	}
	if diagnostics.Health != nil {
		if err := validateHealthURL(diagnostics.Health.URL); err != nil {
			return &Error{Code: "services_config_health_url_invalid", Path: path + "/health/url", Err: err}
		}
		if diagnostics.Health.ExpectedStatus == 0 {
			diagnostics.Health.ExpectedStatus = 200
		} else if diagnostics.Health.ExpectedStatus < 100 || diagnostics.Health.ExpectedStatus > 599 {
			return &Error{Code: "services_config_health_status_invalid", Path: path + "/health/expected_status", Err: errors.New("expected_status must be an HTTP status from 100 through 599")}
		}
		for _, pair := range [][2]string{
			{"identity_field", diagnostics.Health.IdentityField},
			{"version_field", diagnostics.Health.VersionField},
		} {
			if pair[1] != "" && !healthFieldName(pair[1]) {
				return &Error{Code: "services_config_health_field_invalid", Path: path + "/health/" + pair[0], Err: errors.New("health field must be a top-level JSON object key of at most 64 ASCII letters, digits, hyphens, or underscores")}
			}
		}
	}
	if (diagnostics.ExpectedIdentity != "" || diagnostics.ExpectedVersion != "") && diagnostics.Health == nil {
		return &Error{Code: "services_config_diagnostic_source_missing", Path: path, Err: errors.New("identity and version expectations require a local health document")}
	}
	return nil
}

func validateReadiness(readiness *Readiness, path string) error {
	if readiness == nil {
		return nil
	}
	if err := validateDataPath(readiness.ReceiptPath); err != nil {
		return &Error{Code: "services_config_readiness_path_invalid", Path: path + "/receipt_path", Err: err}
	}
	if readiness.MaxAgeSeconds < 1 || readiness.MaxAgeSeconds > 86400 {
		return &Error{Code: "services_config_readiness_age_invalid", Path: path + "/max_age_seconds", Err: errors.New("max_age_seconds must be from 1 through 86400")}
	}
	for _, pair := range [][2]string{
		{"expected_application_id", readiness.ExpectedApplicationID},
		{"expected_revision", readiness.ExpectedRevision},
	} {
		if pair[1] != "" && !diagnosticToken(pair[1]) {
			return &Error{Code: "services_config_readiness_value_invalid", Path: path + "/" + pair[0], Err: errors.New("readiness value must be non-empty, at most 128 characters, and contain no control characters")}
		}
	}
	return nil
}

func validateOrientation(orientation *Orientation, path string) error {
	if orientation == nil {
		return nil
	}
	if len(orientation.Files) < 1 || len(orientation.Files) > 8 {
		return &Error{Code: "services_config_orientation_invalid", Path: path + "/files", Err: errors.New("orientation files must contain from 1 through 8 entries")}
	}
	seen := map[string]bool{}
	for i, file := range orientation.Files {
		filePath := fmt.Sprintf("%s/files/%d", path, i)
		switch file.Role {
		case "log", "heartbeat", "state", "receipt":
		default:
			return &Error{Code: "services_config_orientation_invalid", Path: filePath + "/role", Err: errors.New("orientation role must be log, heartbeat, state, or receipt")}
		}
		if err := validateDataPath(file.Path); err != nil {
			return &Error{Code: "services_config_orientation_invalid", Path: filePath + "/path", Err: err}
		}
		if seen[file.Path] {
			return &Error{Code: "services_config_orientation_invalid", Path: filePath + "/path", Err: errors.New("orientation path is duplicated")}
		}
		seen[file.Path] = true
	}
	return nil
}

func validateDataPath(path string) error {
	if path == "" || len(path) > 4096 || strings.Contains(path, "\x00") || !strings.HasPrefix(path, "/") || strings.HasSuffix(path, "/") {
		return errors.New("path must be absolute and must not end with a slash")
	}
	for _, r := range path {
		if r < 0x20 || r == 0x7f {
			return errors.New("path contains a control character")
		}
	}
	if cleaned := cleanDataPath(path); cleaned != path {
		return errors.New("path must not contain . or .. segments")
	}
	return nil
}

func cleanDataPath(path string) string {
	parts := strings.Split(path, "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		switch part {
		case "", ".":
			continue
		case "..":
			return path + "/.."
		default:
			out = append(out, part)
		}
	}
	return "/" + strings.Join(out, "/")
}

func healthFieldName(value string) bool {
	if value == "" || len(value) > 64 || (value[0] < 'A' || value[0] > 'Z') && (value[0] < 'a' || value[0] > 'z') {
		return false
	}
	for _, r := range value[1:] {
		if (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func diagnosticToken(value string) bool {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || len(trimmed) > 128 || trimmed != value {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validateHealthURL(raw string) error {
	if raw == "" || len(raw) > 2048 {
		return errors.New("health URL must be a non-empty URL of at most 2048 characters")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return errors.New("health URL must be an http URL with no credentials, query, fragment, or opaque component")
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return errors.New("health URL host must be a literal loopback IP address")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return errors.New("health URL port must be a valid TCP port from 1 through 65535")
		}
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
