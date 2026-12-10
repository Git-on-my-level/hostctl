//go:build darwin || linux

package procclaims

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestObserveFindsALiveChildWorkingDirectory(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sleep", "30")
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var obs Observation
	for range 50 { // the child may still be exec'ing
		obs, err = Observe(ctx)
		if err != nil {
			t.Fatalf("observe: %v (%+v)", err, obs)
		}
		for _, p := range obs.Processes {
			if p.PID == cmd.Process.Pid {
				for _, path := range p.Paths {
					if path == dir {
						return
					}
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("child %d in %s not observed among %d processes", cmd.Process.Pid, dir, len(obs.Processes))
}

var _ = os.Getpid
