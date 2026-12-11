package app

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"

	"github.com/Git-on-my-level/hostctl/internal/config"
	serviceconfig "github.com/Git-on-my-level/hostctl/internal/services/config"
)

// The index is deliberately cheaper than doctor: file presence only. The
// inspection commands name the same selected root and never verify secrets.
func contextPrescriptions(root string) []map[string]any {
	rows := []map[string]any{}
	for _, doc := range config.Prescriptions(root) {
		argv := []string{}
		if root != "" {
			if doc.Class == "host" {
				argv = []string{"hostctl", "config", "lint", "--config", root}
			} else {
				argv = []string{"hostctl", doc.Class, "status", "--config", root}
			}
		}
		rows = append(rows, map[string]any{"class": doc.Class, "state": doc.State, "paths": doc.Paths, "inspect_argv": argv})
	}
	return rows
}

func serviceOrientation(root string, hostID *string) map[string]any {
	references := []any{}
	if root == "" {
		return map[string]any{"state": "not_inspected", "evidence": "config root was not selected", "references": references}
	}
	data, err := os.ReadFile(filepath.Join(root, "services", "services.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]any{"state": "absent", "evidence": "services prescription is absent", "references": references}
		}
		return map[string]any{"state": "indeterminate", "evidence": "services prescription could not be read", "references": references}
	}
	decoded, err := serviceconfig.Decode(data)
	if err != nil {
		return map[string]any{"state": "indeterminate", "evidence": "services prescription is malformed", "references": references}
	}
	if hostID == nil || decoded.HostID != *hostID {
		return map[string]any{"state": "indeterminate", "evidence": "services prescription host identity does not match this host", "references": references}
	}
	uid := ""
	if current, err := user.Current(); err == nil {
		uid = current.Uid
	}
	for _, reference := range serviceconfig.SortedReferences(decoded) {
		var domain any
		if reference.Authority.Domain != "" {
			domain = reference.Authority.Domain
		}
		references = append(references, map[string]any{
			"name":             reference.Name,
			"authority_name":   reference.Authority.Name,
			"authority_kind":   reference.Authority.Kind,
			"authority_domain": domain,
			"orientation":      projectServiceOrientation(reference, decoded.Manager, uid),
		})
	}
	return map[string]any{"state": "present", "evidence": "services prescription decoded; recovery argv was not executed", "references": references}
}
