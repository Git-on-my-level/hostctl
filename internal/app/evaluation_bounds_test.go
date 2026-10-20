package app

import (
	"testing"
	"time"

	"hostctl/internal/config"
)

func TestAutomaticEvaluationBoundsDefaultAndOverride(t *testing.T) {
	if got := automaticEvaluationTimeout(nil); got != 15*time.Minute {
		t.Fatalf("nil storage timeout = %s, want 15m", got)
	}
	if got := classEvaluationWorkers(nil); got != 2 {
		t.Fatalf("nil storage workers = %d, want 2", got)
	}
	storage := &config.Storage{}
	if got := automaticEvaluationTimeout(storage); got != 15*time.Minute {
		t.Fatalf("omitted timeout = %s, want 15m", got)
	}
	if got := classEvaluationWorkers(storage); got != 2 {
		t.Fatalf("omitted workers = %d, want 2", got)
	}
	seconds, workers := 2400, 4
	storage.Automatic.EvaluationTimeoutSeconds = &seconds
	storage.Automatic.EvaluationWorkers = &workers
	if got := automaticEvaluationTimeout(storage); got != 40*time.Minute {
		t.Fatalf("prescribed timeout = %s, want 40m", got)
	}
	if got := classEvaluationWorkers(storage); got != 4 {
		t.Fatalf("prescribed workers = %d, want 4", got)
	}
}
