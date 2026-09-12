package app

import "hostctl/internal/config"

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
