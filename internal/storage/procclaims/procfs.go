package procclaims

import (
	"errors"
	"io"
	"os"
	"path/filepath"
)

const maxProcMetadata = 8 << 20

// ProcFSClaims extends the adapter's existing traversal of /proc. The caller
// has already read this PID's cwd and verifies any disappearance. targets are
// the candidate's Spellings.
func ProcFSClaims(pidDir, cwd string, targets []string) (bool, error) {
	args, err := readMetadata(filepath.Join(pidDir, "cmdline"))
	if err != nil {
		return false, err
	}
	argv, err := splitMetadata(args)
	if err != nil {
		return false, err
	}
	if len(argv) == 0 {
		return false, errors.New("process argument list is empty")
	}
	rawEnv, err := readMetadata(filepath.Join(pidDir, "environ"))
	if err != nil {
		return false, err
	}
	env, err := cargoEnv(rawEnv)
	if err != nil {
		return false, err
	}
	if len(targets) == 0 { // Capability admission verifies metadata visibility only.
		return false, nil
	}
	return (process{cwd: cwd, argv: argv, env: env}).claims(targets)
}

func readMetadata(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxProcMetadata+1))
	if err == nil && len(data) > maxProcMetadata {
		return nil, errors.New("process metadata exceeds the read limit")
	}
	return data, err
}
