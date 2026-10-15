package judgment

import (
	"strings"
	"time"
)

// TransientVerdict recognizes both current and pre-retry-metadata host failures.
// These rows are diagnostics, never substitutes for another live evidence read.
func TransientVerdict(v Verdict) bool {
	if v.Decision != "uncertain" || v.Source != SourceHost {
		return false
	}
	const prefix = "host evidence incomplete: "
	// HostVerdict puts all failed local/remote observations in this category.
	// Match the category so later probe failures cannot become TTL-long carries.
	// An unsupported prescribed name requires a config change, not another probe.
	return strings.HasPrefix(v.Reason, prefix) && strings.TrimPrefix(v.Reason, prefix) != "prescribed remote name is unsupported"
}

func RetryDue(v Verdict, now time.Time) bool {
	at, err := time.Parse(time.RFC3339Nano, v.RetryAfter)
	// Missing/invalid scheduling evidence cannot authorize reclaim or suppress a retry.
	return err != nil || !now.Before(at) || at.After(now.Add(15*time.Minute))
}

// StampTransientRetry backs off only repeat failures on this exact candidate.
// The first failure is retried on the next invocation, without a TTL wait.
func StampTransientRetry(v Verdict, previous Verdict, now time.Time) Verdict {
	if !TransientVerdict(v) {
		return v
	}
	v.TransientFailures = 1
	v.RetryAfter = ""
	if previous.Path == v.Path && TransientVerdict(previous) && v.StateDigest != "" && previous.StateDigest == v.StateDigest {
		v.TransientFailures = min(16, previous.TransientFailures+1)
		if v.TransientFailures < 2 {
			v.TransientFailures = 2
		}
	}
	if v.TransientFailures > 1 {
		delay := min(15*time.Minute, time.Minute*time.Duration(1<<min(4, v.TransientFailures-2)))
		v.RetryAfter = now.Add(delay).UTC().Format(time.RFC3339Nano)
	}
	return v
}
