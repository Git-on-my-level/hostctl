package supervisor

import "strings"

// launchdUnitObservation is the small, top-level portion of `launchctl print`
// that can establish the derived unit's native state. launchd nests additional
// state fields under event triggers and other records; those fields are facts
// about a child event, not the unit itself.
type launchdUnitObservation struct {
	TopLevelState string
	JobState      string
	LastExit      string
}

func parseLaunchdUnitObservation(output []byte) launchdUnitObservation {
	var observation launchdUnitObservation
	firstNonEmpty := true
	firstLevel := 0
	headered := false
	for _, raw := range strings.Split(string(output), "\n") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		indent := leadingTabs(raw)
		line := strings.TrimSpace(raw)
		if firstNonEmpty {
			firstNonEmpty = false
			// Native launchctl output wraps the unit in a header and indents
			// its fields by one tab. The synthetic form used by older callers
			// has no header and leaves fields unindented; retain that fallback.
			if indent == 0 && strings.HasSuffix(line, "= {") {
				headered = true
				firstLevel = 1
				continue
			}
		}
		if headered {
			if indent != firstLevel {
				continue
			}
		} else if raw[0] == ' ' || raw[0] == '\t' {
			// Ignore nested fields in the headerless compatibility form too.
			continue
		}
		switch {
		case strings.HasPrefix(line, "state = "):
			observation.TopLevelState = strings.TrimSpace(strings.TrimPrefix(line, "state = "))
		case strings.HasPrefix(line, "job state = "):
			observation.JobState = strings.TrimSpace(strings.TrimPrefix(line, "job state = "))
		case strings.HasPrefix(line, "last exit reason = "):
			observation.LastExit = strings.TrimSpace(strings.TrimPrefix(line, "last exit reason = "))
		}
	}
	return observation
}

func leadingTabs(value string) int {
	count := 0
	for count < len(value) && value[count] == '\t' {
		count++
	}
	return count
}

func (o launchdUnitObservation) Active() bool {
	return o.TopLevelState == "running"
}

func (o launchdUnitObservation) SpawnFailed() bool {
	return o.JobState == "spawn failed"
}
