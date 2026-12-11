package config

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/contract"
	managedconfig "github.com/Git-on-my-level/hostctl/internal/managedfiles/config"
	packageconfig "github.com/Git-on-my-level/hostctl/internal/packages/config"
	secretconfig "github.com/Git-on-my-level/hostctl/internal/secrets/config"
	serviceconfig "github.com/Git-on-my-level/hostctl/internal/services/config"
	"github.com/Git-on-my-level/hostctl/internal/strictjson"
	"github.com/Git-on-my-level/hostctl/internal/workspace"
)

// This is the existing host-root layout, not a filesystem search. Preserve its
// order: legacy identity resolution uses the first available document.
var prescriptionFiles = []struct {
	class string
	paths []string
}{
	{"host", []string{"host.json"}},
	{"storage", []string{"storage/ephemeral.json", "storage/ephemeral.yaml", "storage/ephemeral.yml"}},
	{"secrets", []string{"secrets/secrets.json"}},
	{"packages", []string{"packages/packages.json"}},
	{"managed-files", []string{"managed-files/managed-files.json"}},
	{"services", []string{"services/services.json"}},
	{"workspace", []string{"workspace/workspace.json"}},
}

// Prescription is a document entry, not a verdict about a host capability.
// Presence inspection uses present/absent/ambiguous/indeterminate/not_inspected;
// lint replaces present with valid or invalid after checking the document.
type Prescription struct {
	Class string   `json:"class"`
	Paths []string `json:"paths"`
	State string   `json:"state"`
}

// Prescriptions only inspects the fixed prescription paths. It never reads
// document contents, probes a class authority, or walks the host filesystem.
func Prescriptions(root string) []Prescription {
	rows := make([]Prescription, 0, len(prescriptionFiles))
	var rootErr error
	if root != "" {
		var info os.FileInfo
		info, rootErr = os.Stat(root)
		if rootErr == nil && !info.IsDir() {
			rootErr = errors.New("source is not a directory")
		}
	}
	for _, spec := range prescriptionFiles {
		row := Prescription{Class: spec.class, Paths: []string{}, State: "absent"}
		switch {
		case root == "":
			row.State = "not_inspected"
		case rootErr != nil:
			row.State = "indeterminate"
		default:
			for _, relative := range spec.paths {
				path := filepath.Join(root, relative)
				info, err := os.Lstat(path)
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				if err != nil {
					row.State = "indeterminate"
					continue
				}
				row.Paths = append(row.Paths, path)
				if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
					row.State = "indeterminate"
				}
			}
			if row.State != "indeterminate" {
				if len(row.Paths) == 1 {
					row.State = "present"
				} else if len(row.Paths) > 1 {
					row.State = "ambiguous"
				}
			}
		}
		rows = append(rows, row)
	}
	return rows
}

const maxLintDocumentBytes = 16 << 20

// Lint validates every supported document in one explicit host root. It uses
// the class decoders, never live host identity, Git, accounts, or adapters.
// Expiry is reported as a warning; malformed validity windows are errors.
func Lint(dir string, now time.Time) LintReport {
	report := LintReport{Directory: dir, Classes: []LintClass{}, Warnings: []contract.ConfigDiagnostic{}, Documents: Prescriptions("")}
	root, err := filepath.EvalSymlinks(dir)
	if strings.TrimSpace(dir) == "" || err != nil {
		report.Diagnostics = []contract.ConfigDiagnostic{{Code: "config_source_unresolvable", Message: "config lint requires a resolvable host root", Path: "/source"}}
		return report
	}
	root, err = filepath.Abs(root)
	if err != nil {
		report.Diagnostics = []contract.ConfigDiagnostic{{Code: "config_source_unresolvable", Message: "config root cannot be made absolute", Path: "/source"}}
		return report
	}
	report.Documents = Prescriptions(root)
	var expectedHost string
	present := 0
	for i := range report.Documents {
		row := &report.Documents[i]
		if row.State == "absent" {
			continue
		}
		present++
		if row.State != "present" {
			report.Diagnostics = append(report.Diagnostics, contract.ConfigDiagnostic{Code: "config_document_invalid", Message: "prescription path is ambiguous or cannot be inspected", Path: "/" + row.Class})
			continue
		}
		path := row.Paths[0]
		limit := maxLintDocumentBytes
		if row.Class == "workspace" {
			limit = 64 << 10
		}
		data, limited, readErr := readLintDocument(path, limit)
		if readErr != nil {
			row.State = "invalid"
			report.Limited = report.Limited || limited
			report.Diagnostics = append(report.Diagnostics, contract.ConfigDiagnostic{Code: "config_document_unreadable", Message: "prescription must be a readable regular file within the documented byte limit", Path: path})
			continue
		}
		var header identityHeader
		if row.Class == "storage" {
			storage := lintStorageData(data, now)
			if len(storage.Diagnostics) != 0 {
				row.State = "invalid"
				report.Diagnostics = append(report.Diagnostics, storage.Diagnostics...)
				continue
			}
			// Keep the original storage summary for existing consumers.
			report.Classes, report.ClassCount = storage.Classes, storage.ClassCount
			header = identityHeader{HostID: storage.HostID, SchemaVersion: storage.SchemaVersion, ReviewedAt: storage.ReviewedAt, ValidUntil: storage.ValidUntil}
		} else {
			if err := validateDocument(row.Class, data); err != nil {
				row.State = "invalid"
				// Do not expose decoder errors: they can quote document contents.
				report.Diagnostics = append(report.Diagnostics, contract.ConfigDiagnostic{Code: "config_document_invalid", Message: documentFailureReason(err), Path: path})
				continue
			}
			if err := json.Unmarshal(data, &header); err != nil {
				row.State = "invalid"
				report.Diagnostics = append(report.Diagnostics, contract.ConfigDiagnostic{Code: "config_identity_invalid", Message: "prescription identity could not be decoded", Path: path})
				continue
			}
		}
		row.State = "valid"
		if expectedHost == "" {
			expectedHost = header.HostID
		} else if expectedHost != header.HostID {
			row.State = "invalid"
			report.Diagnostics = append(report.Diagnostics, contract.ConfigDiagnostic{Code: "config_host_mismatch", Message: "prescriptions in one host root must name the same host_id", Path: path})
		}
		if report.Prescription == "" || row.Class == "storage" {
			report.Prescription, report.SchemaVersion, report.HostID = path, header.SchemaVersion, header.HostID
			report.ReviewedAt, report.ValidUntil = header.ReviewedAt, header.ValidUntil
		}
		valid, _ := time.Parse(time.RFC3339, header.ValidUntil)
		if !now.Before(valid) {
			report.Expired = true
			report.Warnings = append(report.Warnings, contract.ConfigDiagnostic{Code: "config_expired", Message: "prescription validity has expired; document validation does not authorize runtime use", Path: path})
		}
	}
	if present == 0 {
		report.Diagnostics = append(report.Diagnostics, contract.ConfigDiagnostic{Code: "config_file_missing", Message: "host root contains no supported prescription documents", Path: "/source"})
	}
	// Storage's shared validator may already have bounded its own diagnostics.
	for _, item := range report.Diagnostics {
		if item.Code == "config_diagnostics_truncated" {
			report.Limited = true
		}
	}
	report.Limited = report.Limited || len(report.Diagnostics) > MaxDiagnostics
	report.Diagnostics = boundedDiagnostics(report.Diagnostics)
	return report
}

// Class error codes explain which rule failed without quoting decoder input.
func documentFailureReason(err error) string {
	switch e := err.(type) {
	case *secretconfig.Error:
		return e.Code
	case *packageconfig.Error:
		return e.Code
	case *managedconfig.Error:
		return e.Code
	case *serviceconfig.Error:
		return e.Code
	default:
		return "prescription failed its identity, syntax, or policy bounds checks"
	}
}

func validateDocument(class string, data []byte) error {
	switch class {
	case "host":
		var header identityHeader
		if err := strictjson.Decode(data, &header); err != nil {
			return err
		}
		reviewed, e1 := time.Parse(time.RFC3339, header.ReviewedAt)
		valid, e2 := time.Parse(time.RFC3339, header.ValidUntil)
		if header.SchemaVersion != "1.0" || header.HostID == "" || e1 != nil || e2 != nil || !valid.After(reviewed) || !strings.HasSuffix(header.ReviewedAt, "Z") || !strings.HasSuffix(header.ValidUntil, "Z") {
			return errors.New("invalid host identity document")
		}
		return nil
	case "secrets":
		_, err := secretconfig.DecodeDocument(data)
		return err
	case "packages":
		_, err := packageconfig.Decode(data)
		return err
	case "managed-files":
		_, err := managedconfig.Decode(data)
		return err
	case "services":
		_, err := serviceconfig.Decode(data)
		return err
	case "workspace":
		_, err := workspace.DecodePolicy(data)
		return err
	default:
		return errors.New("unsupported prescription class")
	}
}

func readLintDocument(path string, limit int) ([]byte, bool, error) {
	// Nonblocking open and fstat also refuse a path replaced with a FIFO
	// between discovery and open, without waiting for a writer.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, false, errors.New("prescription is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if len(data) > limit {
		return nil, true, errors.New("prescription exceeds byte limit")
	}
	return data, false, err
}
