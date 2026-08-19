package contract

import "testing"

func TestNormativeExitTable(t *testing.T) {
	got := []int{ExitOK, ExitUsage, ExitRefusal, ExitPartial, ExitConfig, ExitOperational}
	for want, value := range got {
		if value != want {
			t.Fatalf("exit table[%d]=%d", want, value)
		}
	}
}
