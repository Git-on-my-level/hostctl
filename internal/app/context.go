package app

import (
	"errors"
	"os"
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

// serviceOrientation lists the prescribed services by name and expectation. It
// reads the prescription only, so it reports no live state; services status
// observes the supervisor and carries the inspection and recovery argv.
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
	counts := map[string]int{"total": len(decoded.References)}
	for _, reference := range serviceconfig.SortedReferences(decoded) {
		counts["expect_"+reference.Expect]++
		references = append(references, map[string]any{"name": reference.Name, "expect": reference.Expect})
	}
	return map[string]any{"state": "present", "evidence": "prescription only; hostctl services status observes live state", "counts": counts, "references": references}
}
