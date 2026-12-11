package judgment

import (
	"context"
	"errors"
	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"os/exec"
	"strings"
	"testing"
)

func TestPublisherFailureDoesNotExposeCapturedOutput(t *testing.T) {
	for _, tc := range []struct {
		err  error
		kind string
	}{{context.DeadlineExceeded, "deadline"}, {context.Canceled, "cancelled"}, {boundedexec.ErrOutputLimit, "output_limit"}, {errors.New("sensitive provider detail"), "start_failed"}} {
		got := publisherFailure(tc.err)
		if got.Kind != tc.kind || strings.Contains(got.Error(), "sensitive") {
			t.Fatal(got)
		}
	}
	err := exec.Command("sh", "-c", "echo sensitive-provider-detail >&2; exit 7").Run()
	got := publisherFailure(err)
	if got.Kind != "nonzero_exit" || got.ExitCode == nil || *got.ExitCode != 7 || strings.Contains(got.Error(), "sensitive") {
		t.Fatal(got)
	}
}
