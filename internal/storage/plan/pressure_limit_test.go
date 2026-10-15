package plan

import (
	"hostctl/internal/config"
	"hostctl/internal/storage/eval"
	"testing"
)

func TestAutomaticByteLimitScalesToDeficitWithoutChangingAgeTier(t *testing.T) {
	s := &config.Storage{}
	s.Automatic.MaxBytesGiB = 200
	s.Headroom.TargetFreeGiB = 500
	for _, tt := range []struct{ free, want int64 }{{182, 318}, {450, 200}, {501, 200}} {
		p := &eval.PressureEvidence{FreeBytes: tt.free * (1 << 30), Tier: eval.PressureTierNormal}
		if got := AutomaticByteLimit(s, p); got != tt.want*(1<<30) {
			t.Fatal(got, tt)
		}
		if p.Tier != eval.PressureTierNormal {
			t.Fatal("throughput policy changed deletion age tier")
		}
	}
}
