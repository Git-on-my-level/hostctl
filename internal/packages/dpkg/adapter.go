package dpkg

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/packages"
)

const executablePath = "/usr/bin/dpkg-query"

type Runner interface {
	Run(context.Context, string, []string, []string) ([]byte, error)
}

type Adapter struct {
	Runner  Runner
	Now     func() time.Time
	Timeout time.Duration
}

func New() *Adapter { return &Adapter{} }

func (*Adapter) ID() string      { return "packages/dpkg" }
func (*Adapter) Manager() string { return "dpkg" }

func (a *Adapter) Capabilities(now time.Time) contract.CapabilitySet {
	available := dpkgAvailable()
	status, state := "supported", "complete"
	if !available {
		status, state = "unavailable", "failed"
	}
	bounded := func(constraints map[string]contract.Constraint) map[string]contract.Constraint {
		return packages.WithBoundedness(constraints, a.timeout(), "dpkg-boundedexec@1")
	}
	until := now.Add(30 * time.Second).UTC().Format(time.RFC3339)
	probed := now.UTC().Format(time.RFC3339)
	capability := func(constraints map[string]contract.Constraint) contract.Capability {
		return contract.Capability{Status: status, Executable: available, Constraints: constraints, ProbedAt: probed, ValidUntil: until, ProbeState: state}
	}
	unavailable := contract.Capability{Status: "unavailable", Executable: false, Constraints: map[string]contract.Constraint{
		"catalog_source":      packages.Implementation("unavailable", "dpkg-status-has-no-candidate-catalog@1"),
		"freshness_semantics": packages.Implementation("unavailable", "dpkg-status-has-no-candidate-catalog@1"),
		"network_access":      packages.Implementation(false, "dpkg-query-read-no-network@1"),
		"mutation":            packages.Implementation(false, "dpkg-query-read-no-mutation@1"),
	}, ProbedAt: probed, ValidUntil: until, ProbeState: "failed"}
	unavailable.Constraints = packages.WithBoundedness(unavailable.Constraints, a.timeout(), "dpkg-boundedexec@1")
	return contract.CapabilitySet{
		"package_list": capability(bounded(map[string]contract.Constraint{
			"authority":         packages.Probe("dpkg", executablePath),
			"enumeration_scope": packages.Implementation("authority_snapshot_projected_to_prescription", "dpkg-query-snapshot@1"),
			"version_source":    packages.Implementation("selected_installed_version", "dpkg-query-status@1"),
			"network_access":    packages.Implementation(false, "dpkg-query-read-no-network@1"),
			"mutation":          packages.Implementation(false, "dpkg-query-read-no-mutation@1"),
		})),
		"package_presence": capability(bounded(map[string]contract.Constraint{
			"attribute_source":  packages.Implementation("dpkg_status_database", "dpkg-query-status@1"),
			"prompt_risk":       packages.Implementation(false, "dpkg-query-read-noninteractive@1"),
			"version_semantics": packages.Implementation("selected_installed_version", "dpkg-query-status@1"),
			"network_access":    packages.Implementation(false, "dpkg-query-read-no-network@1"),
			"mutation":          packages.Implementation(false, "dpkg-query-read-no-mutation@1"),
		})),
		"package_catalog_state": unavailable,
	}
}

func (a *Adapter) Snapshot() (packages.Snapshot, error) {
	return a.SnapshotContext(context.Background())
}

func (a *Adapter) SnapshotContext(parent context.Context) (packages.Snapshot, error) {
	if !dpkgAvailable() {
		return packages.Snapshot{}, packages.ErrAuthorityUnavailable
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return packages.Snapshot{}, fmt.Errorf("dpkg snapshot: %w: %w", packages.ErrSnapshotIncomplete, err)
	}
	format := "${binary:Package}\t${Version}\t${db:Status-Abbrev}\n"
	probeCtx, probeCancel := context.WithTimeout(ctx, a.timeout())
	output, err := a.runner().Run(probeCtx, executablePath, []string{"-W", "-f=" + format}, []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL=C"})
	probeErr := probeCtx.Err()
	probeCancel()
	if probeErr != nil {
		err = probeErr
	}
	if err != nil {
		return packages.Snapshot{}, fmt.Errorf("dpkg snapshot: %w: %w", packages.ErrSnapshotIncomplete, err)
	}
	if len(output) > packages.MaxOutputBytes {
		return packages.Snapshot{}, fmt.Errorf("dpkg output exceeded bound: %w: %w", boundedexec.ErrOutputLimit, packages.ErrSnapshotIncomplete)
	}
	observed, err := parseStatus(output)
	if err != nil {
		return packages.Snapshot{}, err
	}
	return packages.Snapshot{ObservedAt: a.now().UTC(), Packages: observed}, nil
}

func parseStatus(output []byte) (map[packages.Identity]packages.Observed, error) {
	if bytes.IndexByte(output, 0) >= 0 {
		return nil, fmt.Errorf("dpkg output contains NUL: %w", packages.ErrSnapshotIncomplete)
	}
	observed := map[packages.Identity]packages.Observed{}
	for _, line := range strings.Split(strings.TrimSuffix(string(output), "\n"), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 3 || fields[0] == "" || fields[1] == "" || len(fields[2]) != 3 {
			return nil, fmt.Errorf("dpkg record is malformed: %w", packages.ErrSnapshotIncomplete)
		}
		if fields[2] != "ii " {
			continue
		}
		identity := packages.Identity{Kind: "deb", Name: fields[0]}
		if _, exists := observed[identity]; exists {
			return nil, fmt.Errorf("dpkg duplicate identity %s: %w", fields[0], packages.ErrSnapshotIncomplete)
		}
		versions := []string{fields[1]}
		sort.Strings(versions)
		observed[identity] = packages.Observed{Identity: identity, Versions: versions, CatalogState: "unavailable"}
	}
	return observed, nil
}

func dpkgAvailable() bool {
	info, err := os.Stat(executablePath)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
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
	stdout, _, err := boundedexec.RunSeparate(ctx, "", environment, 0, packages.MaxOutputBytes, path, args...)
	if err != nil {
		return nil, err
	}
	return stdout, nil
}
