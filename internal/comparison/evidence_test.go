package comparison

import (
	"testing"
	"time"
)

func TestAfterOnlyEvidenceDoesNotMultiplyHumanGate(t *testing.T) {
	calls := 0
	recorder := &Recorder{
		Now: func() time.Time { return time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC) },
		Run: func(argv []string, _ time.Duration) CommandResult {
			calls++
			return CommandResult{Argv: argv, Stdout: []byte("observed\n")}
		},
	}
	steps := []EvidenceStep{
		{Kind: EvidenceCommandOutput, Description: "ordinary bracket", Method: MethodCommand, Argv: []string{"/bin/ordinary"}},
		{Kind: EvidenceCommandOutput, Description: "one attended fixture", Method: MethodCommand, Capture: EvidenceCaptureAfter, Argv: []string{"/bin/attended"}},
	}

	before, _, failures := recorder.captureWindow(steps, "before")
	if len(failures) != 0 || len(before) != 1 || calls != 1 {
		t.Fatalf("before items=%d calls=%d failures=%v", len(before), calls, failures)
	}
	after, _, failures := recorder.captureWindow(steps, "after")
	if len(failures) != 0 || len(after) != 2 || calls != 3 {
		t.Fatalf("after items=%d calls=%d failures=%v", len(after), calls, failures)
	}
}
