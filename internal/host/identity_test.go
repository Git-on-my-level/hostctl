package host

import "testing"

func TestParseMachineID(t *testing.T) {
	got, err := parseMachineID([]byte("0123456789ABCDEF0123456789abcdef\n"))
	if err != nil || got != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("machine-id=%q err=%v", got, err)
	}
	for _, data := range []string{"", "uninitialized\n", "0123", "0123456789abcdef0123456789abcdeg"} {
		if _, err := parseMachineID([]byte(data)); err == nil {
			t.Fatalf("invalid machine-id %q succeeded", data)
		}
	}
}
