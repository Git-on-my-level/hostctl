package app

// scopeFollowupArgv keeps an explicit selection across a suggested command.
// Parse is pure and is the authority for whether the destination accepts a
// selector. In particular config-source commands must not gain --config, and
// class-independent status commands must not gain --class.
//
// Keep selections supplied by the producer (for example a particular review
// class), and copy argv so shared doctor target definitions cannot be changed
// by one invocation. Never propagate approvals, acknowledgements or write flags.
func (a *App) scopeFollowupArgv(origin Request, argv []string) []string {
	if len(argv) == 0 || argv[0] != "hostctl" {
		return argv
	}
	target, err := a.Parse(argv[1:])
	if err != nil {
		return argv
	}
	for _, selection := range []struct{ flag, value, existing string }{
		{"--config", origin.ConfigPath, target.ConfigPath},
		{"--class", origin.Class, target.Class},
	} {
		if selection.value == "" || selection.existing != "" {
			continue
		}
		candidate := append(append([]string{}, argv...), selection.flag, selection.value)
		if _, err := a.Parse(candidate[1:]); err == nil {
			argv = candidate
		}
	}
	return argv
}
