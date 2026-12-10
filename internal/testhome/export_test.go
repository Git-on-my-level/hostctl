package testhome

// ShortSkips returns a copy of the -short skip list, for its own test.
func ShortSkips() map[string][]string {
	copied := make(map[string][]string, len(shortSkips))
	for dir, names := range shortSkips {
		copied[dir] = append([]string(nil), names...)
	}
	return copied
}

// ShortSkipsApplied reports whether this binary set -test.skip for -short.
func ShortSkipsApplied() bool { return shortSkipsApplied }
