package app

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/judgment"
)

func TestJudgeHostPassScalesWithBacklog(t *testing.T) {
	cases := []struct{ backlog, want int }{
		{0, 0}, {50, 50}, {150, 150}, {151, 151}, {600, 600}, {601, 600}, {5000, 600},
	}
	for _, tc := range cases {
		if got := judgeHostPass(tc.backlog); got != tc.want {
			t.Errorf("judgeHostPass(%d)=%d want %d", tc.backlog, got, tc.want)
		}
	}
}

func TestCollectPassEvidenceDoesNotHangAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pass := make([]string, judgeCollectWorkers+4)
	for i := range pass {
		pass[i] = fmt.Sprintf("/no-such-worktree/%d", i)
	}
	done := make(chan struct{})
	go func() {
		collectPassEvidenceWithPrevious(ctx, judgment.NewCollector(), pass, "origin", nil)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("evidence pool deadlocked after cancellation")
	}
}

func TestHostPolicyForClass(t *testing.T) {
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	if p := hostPolicyForClass(config.Class{}, now); p.SalvageConfigured || p.SalvageUniqueAfter != 0 || len(p.IgnorableUntracked) != 0 {
		t.Fatalf("a class without the new members must derive the legacy policy: %+v", p)
	}
	class := config.Class{
		Destroy: &config.Destroy{
			Scope:                       "worktree",
			Salvage:                     "patch",
			SalvageRoot:                 "/var/lib/salvage",
			IgnorableUntracked:          []string{".agent-brief/"},
			UniqueWorkSalvageAfterHours: 336,
		},
	}
	p := hostPolicyForClass(class, now)
	if !p.SalvageConfigured || p.SalvageUniqueAfter != 336*time.Hour {
		t.Fatalf("salvage policy not derived: %+v", p)
	}
	if len(p.IgnorableUntracked) != 1 || p.IgnorableUntracked[0] != ".agent-brief/" {
		t.Fatalf("allowlist not derived: %v", p.IgnorableUntracked)
	}
	noRoot := class
	noRoot.Destroy.SalvageRoot = ""
	if p := hostPolicyForClass(noRoot, now); p.SalvageConfigured {
		t.Fatalf("salvage without a root must not be treated as configured: %+v", p)
	}
}

func TestJudgeRunTimeoutIsLargestPrescribedNeverBelowDefault(t *testing.T) {
	storage := &config.Storage{Classes: map[string]config.Class{
		"none":  {Judgment: &config.Judgment{}},
		"short": {Judgment: &config.Judgment{RunTimeoutSeconds: 60}},
		"long":  {Judgment: &config.Judgment{RunTimeoutSeconds: 2700}},
	}}
	cases := []struct {
		names []string
		want  time.Duration
	}{
		{[]string{"none"}, judgeDefaultRun},
		{[]string{"short"}, judgeDefaultRun},
		{[]string{"none", "long"}, 45 * time.Minute},
		{[]string{"short", "long"}, 45 * time.Minute},
	}
	for _, tc := range cases {
		if got := judgeRunTimeout(storage, tc.names); got != tc.want {
			t.Errorf("judgeRunTimeout(%v)=%s want %s", tc.names, got, tc.want)
		}
	}
	if got := judgeCollectWindow(judgeDefaultRun); got != 7*time.Minute {
		t.Errorf("default collect window %s, want the historical 7m", got)
	}
	if got := judgeCollectWindow(45 * time.Minute); got != 31*time.Minute+30*time.Second {
		t.Errorf("scaled collect window %s", got)
	}
}
