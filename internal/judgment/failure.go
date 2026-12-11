package judgment

import (
	"context"
	"errors"
	"fmt"
	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"os/exec"
)

// PublisherFailure exposes bounded process metadata, never captured output,
// prompt contents, environment values, or the underlying error's free text.
type PublisherFailure struct {
	Kind             string `json:"kind"`
	ExitCode         *int   `json:"exit_code"`
	TimeoutSeconds   int    `json:"timeout_seconds"`
	OutputLimitBytes int    `json:"output_limit_bytes"`
}

func (f *PublisherFailure) Error() string {
	return fmt.Sprintf("publisher %s (timeout_seconds=%d output_limit_bytes=%d)", f.Kind, f.TimeoutSeconds, f.OutputLimitBytes)
}
func publisherFailure(err error) *PublisherFailure {
	f := &PublisherFailure{Kind: "start_failed", TimeoutSeconds: 720, OutputLimitBytes: MaxDocument}
	var exit *exec.ExitError
	switch {
	case errors.Is(err, boundedexec.ErrOutputLimit):
		f.Kind = "output_limit"
	case errors.Is(err, context.DeadlineExceeded):
		f.Kind = "deadline"
	case errors.Is(err, context.Canceled):
		f.Kind = "cancelled"
	case errors.As(err, &exit):
		f.Kind = "nonzero_exit"
		code := exit.ExitCode()
		f.ExitCode = &code
	}
	return f
}
