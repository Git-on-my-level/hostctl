package apply

import "github.com/Git-on-my-level/hostctl/internal/judgment"

// ActionReasonCodes enumerates the registered judgment and recovery reasons
// carried inside per-action reports and journal details rather than messages.
func ActionReasonCodes() []string {
	return append(judgment.CandidateSkipCodes(), "recovery_artifact", "recovery_authorized", "recovery_compacted")
}
