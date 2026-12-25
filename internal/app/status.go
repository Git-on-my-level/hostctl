package app

import "github.com/Git-on-my-level/hostctl/internal/storage/growth"

// summarizeStatus reduces a full status result to what needs attention: the
// rows that are not healthy, and the counts that are not zero. The number of
// healthy rows left out is stated, so the short form never passes for the
// complete one. It returns the kept rows, which it owns.
func summarizeStatus[Row any](result map[string]any, rows []Row, counts map[string]int, healthy func(Row) bool) []Row {
	kept := []Row{}
	for _, row := range rows {
		if !healthy(row) {
			kept = append(kept, row)
		}
	}
	short := map[string]int{"total": counts["total"]}
	for name, count := range counts {
		if count != 0 {
			short[name] = count
		}
	}
	result["references"], result["counts"] = kept, short
	result["healthy_omitted"] = len(rows) - len(kept)
	return kept
}

// summarizeStorageStatus drops the evidence and the per-class trends that did
// not raise an anomaly. Every capacity, headroom and growth figure stays.
func summarizeStorageStatus(result map[string]any) {
	capacity := result["capacity"].(map[string]any)
	for _, name := range []string{"device_membership", "evidence", "allocation_unit_bytes"} {
		delete(capacity, name)
	}
	if history, ok := result["growth_history"].(growth.Report); ok && len(history.Classes) > 0 {
		result["class_trends_omitted"] = len(history.Classes)
		history.Classes = []growth.ClassTrend{}
		result["growth_history"] = history
	}
}
