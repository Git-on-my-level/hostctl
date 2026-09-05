package boundedexec

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func TestTimeout(t *testing.T) {
	start := time.Now()
	_, err := Run(context.Background(), "", nil, 50*time.Millisecond, "sh", "-c", "sleep 10 & wait")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("inherited pipe or descendant escaped deadline")
	}
}
func TestOverflow(t *testing.T) {
	_, err := Run(context.Background(), "", nil, 5*time.Second, "sh", "-c", "yes x")
	if !errors.Is(err, ErrOutputLimit) {
		t.Fatalf("got %v", err)
	}
}
func TestOutput(t *testing.T) {
	b, err := Run(context.Background(), "", os.Environ(), time.Second, "sh", "-c", "printf ok")
	if err != nil || string(b) != "ok" {
		t.Fatalf("%q %v", b, err)
	}
}
