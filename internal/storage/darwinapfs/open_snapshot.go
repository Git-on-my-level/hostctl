package darwinapfs

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// WithOpenHandleBatch gives one evaluation or apply pass a private cache.
// Standalone probes, alternate runners and other platforms retain exact lsof.
func (a *Adapter) WithOpenHandleBatch() *Adapter {
	batch := *a
	if _, native := a.ApplyRunner.(ExecApplyProbeRunner); native && a.processClaims != nil {
		batch.snapshot = &openSnapshot{mount: snapshotMount}
	}
	return &batch
}

type openSnapshot struct {
	mu      sync.Mutex
	mount   func(string) (string, error)
	volume  string
	until   time.Time
	paths   []string
	checked map[string]bool
}

// +f selects the target's filesystem, the same device boundary as +D. Asking
// only for descriptor, type, link count and name keeps the output within the
// normal bounded runner budget. Any ambiguity falls back to inode-based +D.
func (s *openSnapshot) lookup(ctx context.Context, runner ApplyProbeRunner, path string) (present, known bool) {
	target, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(target) {
		return false, false
	}
	volume, err := s.mount(target)
	if err != nil || !filepath.IsAbs(volume) || !withinLiteralPath(volume, target) {
		return false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return false, false
	}
	key := strings.ToLower(target)
	// A second gate on the same target (notably final pre-removal activity)
	// must observe it anew even if the previous check just completed.
	if volume != s.volume || !time.Now().Before(s.until) || s.checked[key] {
		probe, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		out, err := runner.Run(probe, lsofPath, "-nP", "-F0ftkn", "+f", "--", volume)
		s.volume, s.until = volume, time.Now().Add(time.Second)
		s.paths, s.checked = nil, make(map[string]bool)
		if err == nil && probe.Err() == nil && out.ExitCode == 0 && len(out.Stderr) == 0 {
			s.paths = snapshotPaths(out.Stdout)
			for _, name := range s.paths {
				if !withinLiteralPath(strings.ToLower(volume), name) {
					s.paths = nil
					break
				}
			}
		}
	}
	if len(s.paths) == 0 {
		return false, false
	}
	s.checked[key] = true
	for _, name := range s.paths {
		if withinLiteralPath(key, name) {
			return true, true
		}
	}
	return false, true
}

// Parse whole NUL-terminated field sets, including the record newlines. Never
// accept a partial final record, a nameless descriptor, a permission diagnostic
// in a name field, or an open file with another possible hard-link pathname.
func snapshotPaths(data []byte) []string {
	var paths []string
	haveProcess, haveFile := false, false
	for rest := string(data); rest != ""; {
		record, tail, ok := strings.Cut(rest, "\x00\n")
		if !ok || record == "" {
			return nil
		}
		rest = tail
		if record[0] == 'p' {
			if _, err := strconv.ParseUint(record[1:], 10, 32); err != nil || haveProcess && !haveFile {
				return nil
			}
			haveProcess, haveFile = true, false
			continue
		}
		fields := strings.Split(record, "\x00")
		if !haveProcess || len(fields) != 4 || len(fields[0]) < 2 || record[0] != 'f' ||
			!strings.HasPrefix(fields[2], "k") || !strings.HasPrefix(fields[3], "n/") {
			return nil
		}
		switch fd := fields[0][1:]; fd {
		case "cwd", "rtd", "txt", "mem":
		default:
			if _, err := strconv.ParseUint(fd, 10, 32); err != nil {
				return nil
			}
		}
		links, err := strconv.ParseUint(fields[2][1:], 10, 64)
		if err != nil || (fields[1] != "tDIR" && (fields[1] != "tREG" || links > 1)) {
			return nil
		}
		name := fields[3][1:]
		if filepath.Clean(name) != name || strings.ContainsAny(name, "\\\r\n") {
			return nil
		}
		paths = append(paths, strings.ToLower(name))
		haveFile = true
	}
	if !haveFile {
		return nil
	}
	return paths
}
