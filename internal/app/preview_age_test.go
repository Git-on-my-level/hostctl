package app

import (
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/judgment"
)

func TestPreviewAgesRespectNonnegativeContract(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name string
		at   time.Time
		want int
	}{
		{"future_clock_correction", now.Add(49 * time.Hour), 0},
		{"future_less_than_day", now.Add(time.Hour), 0},
		{"past", now.Add(-73 * time.Hour), 3},
		{"unknown", time.Time{}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ageDays(tc.at, now); got != tc.want {
				t.Fatalf("direct preview age=%d want=%d", got, tc.want)
			}
			e := judgment.Evidence{DirectoryMtime: tc.at.Format(time.RFC3339Nano)}
			if got := previewAgeDays(e); got != tc.want {
				t.Fatalf("predicted preview age=%d want=%d", got, tc.want)
			}
		})
	}
}
