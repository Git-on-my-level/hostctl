package darwinapfs

import (
	"context"
	"testing"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/storage/model"
)

type refusingRunner struct{ t *testing.T }

func (r refusingRunner) Run(_ context.Context, name string, _ ...string) (ApplyProbeOutput, error) {
	if name == lsofPath {
		r.t.Fatalf("lsof ran although an open-handle probe was supplied")
	}
	return ApplyProbeOutput{ExitCode: -1}, context.Canceled
}

func TestOpenHandleProbeReplacesLsofAndPassesRefusalsThrough(t *testing.T) {
	calls := 0
	a := &Adapter{ApplyRunner: refusingRunner{t: t}, OpenHandleProbe: func(_ context.Context, path string, directory bool) model.ApplySafety {
		calls++
		if path != "/target" || !directory {
			t.Fatalf("probe received %q directory=%v", path, directory)
		}
		return model.ApplySafety{Safe: false, Code: "open_handle_present", Detail: "held"}
	}}
	if v := a.ProbeOpenHandles(context.Background(), "/target", true); v.Safe || v.Code != "open_handle_present" || calls != 1 {
		t.Fatalf("refusal lost: %+v calls=%d", v, calls)
	}
}

func TestOpenHandleProbeClearAnswerAfterDeadlineRefuses(t *testing.T) {
	a := &Adapter{OpenHandleProbe: func(ctx context.Context, _ string, _ bool) model.ApplySafety {
		<-ctx.Done()
		return model.ApplySafety{Safe: true, Code: "open_handle_probe_clear"}
	}, Timeout: 10 * time.Millisecond, DirectoryProbeTimeout: 10 * time.Millisecond}
	if v := a.ProbeOpenHandles(context.Background(), "/target", true); v.Safe || v.Code != "open_handle_probe_timeout" {
		t.Fatalf("a clear answer delivered after the deadline was admitted: %+v", v)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	a.OpenHandleProbe = func(context.Context, string, bool) model.ApplySafety {
		called = true
		return model.ApplySafety{Safe: true}
	}
	if v := a.ProbeOpenHandles(ctx, "/target", false); v.Safe || called {
		t.Fatalf("a probe started after its deadline: %+v called=%v", v, called)
	}
}

func TestSharedConstraintsComposeTheDarwinProjection(t *testing.T) {
	apply := applyBaselineConstraints()
	for name, value := range GitContentProbeConstraints() {
		if got := apply[name]; got.Basis != value.Basis || *got.Evidence != *value.Evidence {
			t.Fatalf("class_apply %s = %+v, shared = %+v", name, got, value)
		}
	}
	shared := WorktreeReclaimConstraints()
	for _, name := range []string{"registered_worktree_probe", "worktree_state_apply_recheck", "active_claim_apply_recheck", "reclaim_recoverability", "ignored_copies_of_primary", "ignored_salvage", "ignored_disposal", "judgment_admission"} {
		if shared[name].Basis != "implementation" {
			t.Fatalf("shared worktree constraint %s missing: %+v", name, shared[name])
		}
	}
}
