package homebrew

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/user"
	"sort"
	"strings"
	"time"

	"hostctl/internal/boundedexec"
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
	bounded := func(constraints map[string]contract.Constraint) map[string]contract.Constraint {
		return packages.WithBoundedness(constraints, a.timeout(), "homebrew-boundedexec@1")
	}
	until := now.Add(30 * time.Second).UTC().Format(time.RFC3339)
	probed := now.UTC().Format(time.RFC3339)
	capability := func(constraints map[string]contract.Constraint) contract.Capability {
		return contract.Capability{Status: status, Executable: available, Constraints: constraints, ProbedAt: probed, ValidUntil: until, ProbeState: state}
	}
	return contract.CapabilitySet{
		"package_list": capability(bounded(map[string]contract.Constraint{
			"authority":         packages.Probe("homebrew", path),
			"enumeration_scope": packages.Implementation("authority_snapshot_projected_to_prescription", "homebrew-list-snapshot@1"),
			"version_source":    packages.Implementation("installed_kegs", "homebrew-list-versions@1"),
			"network_access":    packages.Implementation(false, "homebrew-read-no-network@1"),
			"mutation":          packages.Implementation(false, "homebrew-read-no-mutation@1"),
		})),
		"package_presence": capability(bounded(map[string]contract.Constraint{
			"attribute_source":  packages.Implementation("homebrew_installed_database", "homebrew-list-snapshot@1"),
			"prompt_risk":       packages.Implementation(false, "homebrew-read-noninteractive@1"),
			"version_semantics": packages.Implementation("set_of_installed_versions", "homebrew-list-versions@1"),
			"network_access":    packages.Implementation(false, "homebrew-read-no-network@1"),
			"mutation":          packages.Implementation(false, "homebrew-read-no-mutation@1"),
		})),
		"package_catalog_state": capability(bounded(map[string]contract.Constraint{
			"catalog_source":      packages.Implementation("homebrew_local_formula_and_cask_catalog", "homebrew-outdated-json-v2@1"),
			"freshness_semantics": packages.Implementation("current_in_installed_local_catalog", "homebrew-no-auto-update@1"),
			"network_access":      packages.Implementation(false, "homebrew-read-no-network@1"),
			"mutation":            packages.Implementation(false, "homebrew-read-no-mutation@1"),
		})),
	}
}

func (a *Adapter) Snapshot() (packages.Snapshot, error) {
	return a.SnapshotContext(context.Background())
}

func (a *Adapter) SnapshotContext(parent context.Context) (packages.Snapshot, error) {
	path, ok := brewExecutable()
	if !ok {
		return packages.Snapshot{}, packages.ErrAuthorityUnavailable
	}
	if parent == nil {
		parent = context.Background()
	}
	classCtx, classCancel := context.WithTimeout(parent, 2*time.Minute)
	defer classCancel()
	observed := map[packages.Identity]packages.Observed{}
	for _, query := range []struct {
		kind string
		args []string
	}{{kind: "formula", args: []string{"list", "--formula", "--versions"}}, {kind: "cask", args: []string{"list", "--cask", "--versions"}}} {
		ctx, cancel := context.WithTimeout(classCtx, a.timeout())
		output, err := a.runner().Run(ctx, path, query.args, brewEnvironment())
		ctxErr := ctx.Err()
		cancel()
		if ctxErr != nil {
			err = ctxErr
		}
		if err != nil {
			return packages.Snapshot{}, fmt.Errorf("homebrew %s snapshot: %w: %w", query.kind, packages.ErrSnapshotIncomplete, err)
		}
		if len(output) > packages.MaxOutputBytes {
			return packages.Snapshot{}, fmt.Errorf("homebrew %s output exceeded bound: %w: %w", query.kind, boundedexec.ErrOutputLimit, packages.ErrSnapshotIncomplete)
		}
		if err := parseList(output, query.kind, observed); err != nil {
			return packages.Snapshot{}, err
		}
	}
	for identity, item := range observed {
		item.CatalogState = "current"
		observed[identity] = item
	}
	for _, query := range []struct {
		kind string
		args []string
	}{{kind: "formula", args: []string{"outdated", "--formula", "--json=v2"}}, {kind: "cask", args: []string{"outdated", "--cask", "--json=v2"}}} {
		ctx, cancel := context.WithTimeout(classCtx, a.timeout())
		output, err := a.runner().Run(ctx, path, query.args, brewEnvironment())
		ctxErr := ctx.Err()
		cancel()
		if ctxErr != nil {
			err = ctxErr
		}
		if err != nil || len(output) > packages.MaxOutputBytes {
			if err == nil {
				err = fmt.Errorf("output exceeded bound: %w", boundedexec.ErrOutputLimit)
			}
			return packages.Snapshot{}, fmt.Errorf("homebrew %s catalog snapshot: %w: %w", query.kind, packages.ErrSnapshotIncomplete, err)
		}
		if err := parseOutdated(output, query.kind, observed); err != nil {
			return packages.Snapshot{}, err
		}
	}
	return packages.Snapshot{ObservedAt: a.now().UTC(), Packages: observed}, nil
}

type outdatedDocument struct {
	Formulae []struct {
		Name string `json:"name"`
	} `json:"formulae"`
	Casks []struct {
		Token string `json:"token"`
	} `json:"casks"`
}

func parseOutdated(output []byte, kind string, observed map[packages.Identity]packages.Observed) error {
	decoder := json.NewDecoder(bytes.NewReader(output))
	var document outdatedDocument
	if err := decoder.Decode(&document); err != nil {
		return fmt.Errorf("homebrew outdated output is malformed: %w", packages.ErrSnapshotIncomplete)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return fmt.Errorf("homebrew outdated output has trailing data: %w", packages.ErrSnapshotIncomplete)
	}
	names := []string{}
	if kind == "formula" {
		if len(document.Casks) != 0 {
			return fmt.Errorf("homebrew formula outdated output contains casks: %w", packages.ErrSnapshotIncomplete)
		}
		for _, item := range document.Formulae {
			names = append(names, item.Name)
		}
	} else {
		if len(document.Formulae) != 0 {
			return fmt.Errorf("homebrew cask outdated output contains formulae: %w", packages.ErrSnapshotIncomplete)
		}
		for _, item := range document.Casks {
			names = append(names, item.Token)
		}
	}
	seen := map[string]bool{}
	for _, name := range names {
		identity := packages.Identity{Kind: kind, Name: name}
		item, ok := observed[identity]
		if name == "" || seen[name] || !ok {
			return fmt.Errorf("homebrew outdated identity %s/%s is invalid: %w", kind, name, packages.ErrSnapshotIncomplete)
		}
		seen[name] = true
		item.CatalogState = "outdated"
		observed[identity] = item
	}
	return nil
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
		destination[identity] = packages.Observed{Identity: identity, Versions: versions, CatalogState: "unavailable"}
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
	stdout, _, err := boundedexec.RunSeparate(ctx, "", environment, 0, packages.MaxOutputBytes, path, args...)
	if err != nil {
		return nil, err
	}
	return stdout, nil
}
