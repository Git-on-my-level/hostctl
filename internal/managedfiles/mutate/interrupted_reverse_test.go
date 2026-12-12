package mutate

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
	"time"
)

func TestReverseInterruptedAtReceiptBoundary(t *testing.T) {
	const prior = "../prior-link"
	for _, stage := range []string{"before-replacement", "after-replacement", "committed"} {
		t.Run(stage, func(t *testing.T) {
			a, target := fixtureArtifact(t, "wrong_link", prior)
			now := time.Unix(1800000000, 0).UTC()
			applied, err := Execute(a, "forward", false, now)
			if err != nil || applied.Applied != 1 {
				t.Fatalf("apply: %+v, %v", applied, err)
			}
			data, err := os.ReadFile(applied.ReceiptPath)
			if err != nil {
				t.Fatal(err)
			}
			var receipt Receipt
			if err := json.Unmarshal(data, &receipt); err != nil {
				t.Fatal(err)
			}
			if stage != "before-replacement" {
				if r, err := Execute(a, "reverse", false, now.Add(time.Second)); err != nil || r.Applied != 1 {
					t.Fatalf("reverse: %+v, %v", r, err)
				}
			}
			if stage == "committed" {
				r, err := Execute(a, "reverse", false, now.Add(2*time.Second))
				if err != nil || r.Mutated || r.Unchanged != 1 {
					t.Fatalf("completed rollback replay: %+v, %v", r, err)
				}
			} else {
				// Simulate a process exit after durable intent, on either side of the rename.
				entry := receipt.Actions["doc"]
				entry.State = "reversing"
				receipt.Actions["doc"] = entry
				pending, err := json.Marshal(receipt)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(applied.ReceiptPath, pending, 0600); err != nil {
					t.Fatal(err)
				}
				for _, direction := range []string{"reverse", "forward"} {
					if r, err := Execute(a, direction, false, now.Add(2*time.Second)); err == nil || r.Mutated {
						t.Fatalf("%s accepted ambiguous rollback: %+v, %v", direction, r, err)
					}
					got, err := os.ReadFile(applied.ReceiptPath)
					if err != nil || !bytes.Equal(got, pending) {
						t.Fatalf("%s lost the interrupted intent: %v", direction, err)
					}
				}
			}
			want := prior
			if stage == "before-replacement" {
				want = a.Actions[0].DesiredLinkText
			}
			if got, err := os.Readlink(target); err != nil || got != want {
				t.Fatalf("target = %q, %v, want %q", got, err, want)
			}
		})
	}
}
