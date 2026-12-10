package supervisor

import (
	"os"
	"path/filepath"
)

// DerivedLogLimitBytes bounds each log file hostctl's derived units append to.
const DerivedLogLimitBytes = 64 << 20

// derivedLogNames are the files derived supervisor units point stdout and
// stderr at, in the per-platform log directories below.
var derivedLogNames = []string{
	"storage-auto.log", "storage-auto.err.log",
	"storage-judge.log", "storage-judge.err.log",
	"storage-claims.log", "storage-claims.err.log",
	"config-source-update.log", "config-source-update.err.log",
}

var derivedLogDirs = []string{"Library/Logs/hostctl", ".local/state/hostctl"}

// RotateOwnLogs keeps derived unit logs bounded without a resident process or
// a privileged rotation service. It acts only on a file that is both a log
// path hostctl derived and the exact inode this process's stdout or stderr is
// writing to, so it can never rotate a file it does not own. An over-limit
// file is renamed to "<name>.1", replacing the previous generation: this run
// keeps appending to the renamed inode and the supervisor opens a fresh file
// on the next run. Nothing is truncated or lost mid-run. It returns the paths
// rotated; failures are ignored because a log must never stop maintenance.
func RotateOwnLogs(home string, limit int64) []string {
	if home == "" || limit <= 0 {
		return nil
	}
	var streams []os.FileInfo
	for _, f := range []*os.File{os.Stdout, os.Stderr} {
		if info, err := f.Stat(); err == nil && info.Mode().IsRegular() {
			streams = append(streams, info)
		}
	}
	var rotated []string
	for _, dir := range derivedLogDirs {
		for _, name := range derivedLogNames {
			path := filepath.Join(home, dir, name)
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() || info.Size() <= limit {
				continue
			}
			for _, stream := range streams {
				if os.SameFile(stream, info) {
					if os.Rename(path, path+".1") == nil {
						rotated = append(rotated, path)
					}
					break
				}
			}
		}
	}
	return rotated
}
