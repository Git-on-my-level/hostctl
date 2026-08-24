package homebrew

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"sort"
	"strings"
	"time"

	"hostctl/internal/contract"
	"hostctl/internal/packages"
)

var executableCandidates = []string{"/opt/homebrew/bin/brew", "/usr/local/bin/brew"}

type Runner interface {
	Run(context.Context, string, []string, []string) ([]byte, error)
}

type Adapter struct {
	Runner  Runner
	Now     func() time.Time
	Timeout time.Duration
}

func New() *Adapter { return &Adapter{} }

func (*Adapter) ID() string      { return "packages/homebrew" }
func (*Adapter) Manager() string { return "homebrew" }

func (a *Adapter) Capabilities(now time.Time) contract.CapabilitySet {
	path, available := brewExecutable()
	status, state := "supported", "complete"
	if !available {
		status, state = "unavailable", "failed"
		path = "checked:/opt/homebrew/bin/brew,/usr/local/bin/brew"
	}
	until := now.Add(30 * time.Second).UTC().Format(time.RFC3339)
	probed := now.UTC().Format(time.RFC3339)
	capability := func(constraints map[string]contract.Constraint) contract.Capability {
		return contract.Capability{Status: status, Executable: available, Constraints: constraints, ProbedAt: probed, ValidUntil: until, ProbeState: state}
	}
	return contract.CapabilitySet{
		"package_list": capability(map[string]contract.Constraint{
			"authority":         packages.Probe("homebrew", path),
			"enumeration_scope": packages.Implementation("authority_snapshot_projected_to_prescription", "homebrew-list-snapshot@1"),
			"version_source":    packages.Implementation("installed_kegs", "homebrew-list-versions@1"),
			"network_access":    packages.Implementation(false, "homebrew-read-no-network@1"),
			"mutation":          packages.Implementation(false, "homebrew-read-no-mutation@1"),
		}),
		"package_presence": capability(map[string]contract.Constraint{
			"attribute_source":  packages.Implementation("homebrew_installed_database", "homebrew-list-snapshot@1"),
			"prompt_risk":       packages.Implementation(false, "homebrew-read-noninteractive@1"),
			"version_semantics": packages.Implementation("set_of_installed_versions", "homebrew-list-versions@1"),
			"network_access":    packages.Implementation(false, "homebrew-read-no-network@1"),
			"mutation":          packages.Implementation(false, "homebrew-read-no-mutation@1"),
		}),
	}
}

func (a *Adapter) Snapshot() (packages.Snapshot, error) {
	path, ok := brewExecutable()
	if !ok {
		return packages.Snapshot{}, packages.ErrAuthorityUnavailable
	}
	observed := map[packages.Identity]packages.Observed{}
	for _, query := range []struct {
		kind string
		args []string
	}{{kind: "formula", args: []string{"list", "--formula", "--versions"}}, {kind: "cask", args: []string{"list", "--cask", "--versions"}}} {
		ctx, cancel := context.WithTimeout(context.Background(), a.timeout())
		output, err := a.runner().Run(ctx, path, query.args, brewEnvironment())
		cancel()
		if err != nil {
			return packages.Snapshot{}, fmt.Errorf("homebrew %s snapshot: %w", query.kind, packages.ErrSnapshotIncomplete)
		}
		if len(output) > packages.MaxOutputBytes {
			return packages.Snapshot{}, fmt.Errorf("homebrew %s output exceeded bound: %w", query.kind, packages.ErrSnapshotIncomplete)
		}
		if err := parseList(output, query.kind, observed); err != nil {
			return packages.Snapshot{}, err
		}
	}
	return packages.Snapshot{ObservedAt: a.now().UTC(), Packages: observed}, nil
}

func parseList(output []byte, kind string, destination map[packages.Identity]packages.Observed) error {
	if bytes.IndexByte(output, 0) >= 0 {
		return fmt.Errorf("homebrew output contains NUL: %w", packages.ErrSnapshotIncomplete)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return fmt.Errorf("homebrew record has no version: %w", packages.ErrSnapshotIncomplete)
		}
		identity := packages.Identity{Kind: kind, Name: fields[0]}
		if _, exists := destination[identity]; exists {
			return fmt.Errorf("homebrew duplicate identity %s/%s: %w", kind, fields[0], packages.ErrSnapshotIncomplete)
		}
		versions := append([]string(nil), fields[1:]...)
		sort.Strings(versions)
		destination[identity] = packages.Observed{Identity: identity, Versions: versions}
	}
	return nil
}

func brewExecutable() (string, bool) {
	for _, path := range executableCandidates {
		info, err := os.Stat(path)
		if err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return path, true
		}
	}
	return "", false
}

func brewEnvironment() []string {
	home := ""
	if current, err := user.Current(); err == nil {
		home = current.HomeDir
	}
	return []string{
		"HOME=" + home,
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		"HOMEBREW_NO_AUTO_UPDATE=1",
		"HOMEBREW_NO_ANALYTICS=1",
		"HOMEBREW_NO_ENV_HINTS=1",
	}
}

func (a *Adapter) runner() Runner {
	if a.Runner != nil {
		return a.Runner
	}
	return systemRunner{}
}

func (a *Adapter) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Adapter) timeout() time.Duration {
	if a.Timeout > 0 {
		return a.Timeout
	}
	return 15 * time.Second
}

type systemRunner struct{}

func (systemRunner) Run(ctx context.Context, path string, args, environment []string) ([]byte, error) {
	command := exec.CommandContext(ctx, path, args...)
	command.Env = environment
	command.Stdin = nil
	var stdout boundedBuffer
	command.Stdout = &stdout
	command.Stderr = io.Discard
	err := command.Run()
	if stdout.overflow {
		return nil, errors.New("authority output exceeded bound")
	}
	if err != nil {
		return nil, err
	}
	return stdout.Bytes(), nil
}

type boundedBuffer struct {
	bytes.Buffer
	overflow bool
}

func (buffer *boundedBuffer) Write(value []byte) (int, error) {
	if buffer.Len()+len(value) > packages.MaxOutputBytes {
		buffer.overflow = true
		return len(value), nil
	}
	return buffer.Buffer.Write(value)
}
