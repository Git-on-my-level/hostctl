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

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/packages"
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
			"catalog_source":      packages.Implementation("homebrew_installed_catalog_identity_and_outdated_json_v2", "homebrew-info-outdated-json-v2@1"),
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
	for _, query := range []struct {
		kind string
		args []string
	}{{kind: "formula", args: []string{"info", "--json=v2", "--installed", "--formula"}}, {kind: "cask", args: []string{"info", "--json=v2", "--installed", "--cask"}}} {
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
			return packages.Snapshot{}, fmt.Errorf("homebrew %s catalog identity snapshot: %w: %w", query.kind, packages.ErrSnapshotIncomplete, err)
		}
		canonicalToList, mirrors, err := reconcileCatalogIdentity(output, query.kind, observed)
		if err != nil {
			return packages.Snapshot{}, err
		}
		outdatedArgs := []string{"outdated", "--formula", "--json=v2"}
		if query.kind == "cask" {
			outdatedArgs = []string{"outdated", "--cask", "--json=v2"}
		}
		ctx, cancel = context.WithTimeout(classCtx, a.timeout())
		output, err = a.runner().Run(ctx, path, outdatedArgs, brewEnvironment())
		ctxErr = ctx.Err()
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
		if err := applyOutdated(output, query.kind, observed, canonicalToList, mirrors); err != nil {
			return packages.Snapshot{}, err
		}
		markReconciledCurrent(observed, canonicalToList, mirrors)
	}
	return packages.Snapshot{ObservedAt: a.now().UTC(), Packages: observed}, nil
}

type outdatedDocument struct {
	Formulae []struct {
		Name string `json:"name"`
	} `json:"formulae"`
	Casks []struct {
		Name string `json:"name"`
	} `json:"casks"`
}

type catalogRecord struct {
	canonical string
	fullName  string
	aliases   []string
	versions  []string
}

func applyOutdated(output []byte, kind string, observed map[packages.Identity]packages.Observed, canonicalToList map[string]packages.Identity, mirrors map[packages.Identity][]packages.Identity) error {
	if kind != "formula" && kind != "cask" {
		return fmt.Errorf("homebrew catalog kind is invalid: %w", packages.ErrSnapshotIncomplete)
	}
	decoder := json.NewDecoder(bytes.NewReader(output))
	var document outdatedDocument
	if err := decoder.Decode(&document); err != nil {
		return fmt.Errorf("homebrew outdated output is malformed: %w", packages.ErrSnapshotIncomplete)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return fmt.Errorf("homebrew outdated output has trailing data: %w", packages.ErrSnapshotIncomplete)
	}
	if document.Formulae == nil || document.Casks == nil {
		return fmt.Errorf("homebrew outdated arrays are missing or null: %w", packages.ErrSnapshotIncomplete)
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
			names = append(names, item.Name)
		}
	}
	seen := map[string]bool{}
	for _, name := range names {
		if name == "" || seen[name] {
			return fmt.Errorf("homebrew outdated identity %s/%s is invalid: %w", kind, name, packages.ErrSnapshotIncomplete)
		}
		seen[name] = true
		listIdentity, ok := canonicalToList[name]
		if !ok {
			return fmt.Errorf("homebrew outdated identity %s/%s is unknown: %w", kind, name, packages.ErrSnapshotIncomplete)
		}
		setCatalogState(observed, listIdentity, "outdated", mirrors[listIdentity])
	}
	return nil
}

func markReconciledCurrent(observed map[packages.Identity]packages.Observed, canonicalToList map[string]packages.Identity, mirrors map[packages.Identity][]packages.Identity) {
	seen := map[packages.Identity]bool{}
	for _, listIdentity := range canonicalToList {
		if seen[listIdentity] {
			continue
		}
		seen[listIdentity] = true
		if observed[listIdentity].CatalogState == "outdated" {
			continue
		}
		setCatalogState(observed, listIdentity, "current", mirrors[listIdentity])
	}
}

func setCatalogState(observed map[packages.Identity]packages.Observed, identity packages.Identity, state string, mirrors []packages.Identity) {
	item := observed[identity]
	item.CatalogState = state
	observed[identity] = item
	for _, mirror := range mirrors {
		mirrorItem := observed[mirror]
		mirrorItem.CatalogState = state
		observed[mirror] = mirrorItem
	}
}

func reflectVersionsEqual(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func reconcileCatalogIdentity(output []byte, kind string, observed map[packages.Identity]packages.Observed) (map[string]packages.Identity, map[packages.Identity][]packages.Identity, error) {
	records, err := parseInfoInstalled(output, kind)
	if err != nil {
		return nil, nil, err
	}
	index := map[string]*catalogRecord{}
	for _, record := range records {
		for _, name := range record.names() {
			if name == "" {
				return nil, nil, fmt.Errorf("homebrew %s catalog identity is invalid: %w", kind, packages.ErrSnapshotIncomplete)
			}
			existing, exists := index[name]
			if exists && existing != record {
				return nil, nil, fmt.Errorf("homebrew %s catalog identity %s collides: %w", kind, name, packages.ErrSnapshotIncomplete)
			}
			index[name] = record
		}
	}
	canonicalToList := map[string]packages.Identity{}
	mirrors := map[packages.Identity][]packages.Identity{}
	matched := map[*catalogRecord]bool{}
	// Freeze the native population before adding alternate lookup identities.
	// Iterating a map while inserting mirrors can revisit those new entries.
	identities := make([]packages.Identity, 0, len(observed))
	for identity := range observed {
		if identity.Kind == kind {
			identities = append(identities, identity)
		}
	}
	sort.Slice(identities, func(i, j int) bool { return identities[i].Name < identities[j].Name })
	for _, listIdentity := range identities {
		item := observed[listIdentity]
		record, ok := index[listIdentity.Name]
		if !ok {
			continue
		}
		if !versionsEqual(item.Versions, record.versions) {
			return nil, nil, fmt.Errorf("homebrew %s identity %s has inconsistent installed versions: %w", kind, listIdentity.Name, packages.ErrSnapshotIncomplete)
		}
		if prior, exists := canonicalToList[record.canonical]; exists && prior != listIdentity {
			return nil, nil, fmt.Errorf("homebrew %s catalog identity %s collides: %w", kind, record.canonical, packages.ErrSnapshotIncomplete)
		}
		canonicalToList[record.canonical] = listIdentity
		matched[record] = true
		if record.fullName != "" && record.fullName != listIdentity.Name {
			fullIdentity := packages.Identity{Kind: kind, Name: record.fullName}
			if _, exists := observed[fullIdentity]; exists {
				return nil, nil, fmt.Errorf("homebrew %s catalog identity %s collides: %w", kind, record.fullName, packages.ErrSnapshotIncomplete)
			}
			// A lookup alias is the same native observation, not another package.
			observed[fullIdentity] = packages.Observed{Identity: listIdentity, Versions: append([]string(nil), item.Versions...), CatalogState: item.CatalogState}
			mirrors[listIdentity] = append(mirrors[listIdentity], fullIdentity)
		}
	}
	for _, record := range records {
		if !matched[record] {
			return nil, nil, fmt.Errorf("homebrew catalog installation has no matching list observation: %w", packages.ErrSnapshotIncomplete)
		}
	}
	return canonicalToList, mirrors, nil
}

func (record *catalogRecord) names() []string {
	names := []string{record.canonical}
	if record.fullName != "" && record.fullName != record.canonical {
		names = append(names, record.fullName)
	}
	return append(names, record.aliases...)
}

func parseInfoInstalled(output []byte, kind string) ([]*catalogRecord, error) {
	if kind != "formula" && kind != "cask" {
		return nil, fmt.Errorf("homebrew catalog kind is invalid: %w", packages.ErrSnapshotIncomplete)
	}
	decoder := json.NewDecoder(bytes.NewReader(output))
	var top map[string]json.RawMessage
	if err := decoder.Decode(&top); err != nil {
		return nil, fmt.Errorf("homebrew %s catalog identity output is malformed: %w", kind, packages.ErrSnapshotIncomplete)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("homebrew %s catalog identity output has trailing data: %w", kind, packages.ErrSnapshotIncomplete)
	}
	formulaeRaw, haveFormulae := top["formulae"]
	casksRaw, haveCasks := top["casks"]
	if !haveFormulae || !haveCasks || bytes.Equal(formulaeRaw, []byte("null")) || bytes.Equal(casksRaw, []byte("null")) {
		return nil, fmt.Errorf("homebrew %s catalog identity output is malformed: %w", kind, packages.ErrSnapshotIncomplete)
	}
	var formulae, casks []json.RawMessage
	if json.Unmarshal(formulaeRaw, &formulae) != nil || formulae == nil ||
		json.Unmarshal(casksRaw, &casks) != nil || casks == nil {
		return nil, fmt.Errorf("homebrew catalog arrays are invalid: %w", packages.ErrSnapshotIncomplete)
	}
	if kind == "formula" {
		if len(casks) != 0 {
			return nil, fmt.Errorf("homebrew formula catalog identity output contains casks: %w", packages.ErrSnapshotIncomplete)
		}
		return parseFormulaInfoRecords(formulaeRaw)
	}
	if len(formulae) != 0 {
		return nil, fmt.Errorf("homebrew cask catalog identity output contains formulae: %w", packages.ErrSnapshotIncomplete)
	}
	return parseCaskInfoRecords(casksRaw)
}

func parseFormulaInfoRecords(raw json.RawMessage) ([]*catalogRecord, error) {
	var formulae []struct {
		Name      string   `json:"name"`
		FullName  string   `json:"full_name"`
		Aliases   []string `json:"aliases"`
		Oldnames  []string `json:"oldnames"`
		Installed []struct {
			Version string `json:"version"`
		} `json:"installed"`
	}
	if err := json.Unmarshal(raw, &formulae); err != nil {
		return nil, fmt.Errorf("homebrew formula catalog identity output is malformed: %w", packages.ErrSnapshotIncomplete)
	}
	records := make([]*catalogRecord, 0, len(formulae))
	for _, formula := range formulae {
		if formula.Name == "" || formula.FullName == "" {
			return nil, fmt.Errorf("homebrew formula catalog identity output is malformed: %w", packages.ErrSnapshotIncomplete)
		}
		versions := formulaInstalledVersions(formula.Installed)
		if len(versions) == 0 {
			return nil, fmt.Errorf("homebrew formula catalog identity %s has no installed version: %w", formula.Name, packages.ErrSnapshotIncomplete)
		}
		record := &catalogRecord{canonical: formula.FullName, fullName: formula.FullName, versions: versions}
		record.aliases = append([]string{formula.Name}, formula.Aliases...)
		record.aliases = append(record.aliases, formula.Oldnames...)
		records = append(records, record)
	}
	return records, nil
}

func parseCaskInfoRecords(raw json.RawMessage) ([]*catalogRecord, error) {
	var casks []struct {
		Token     string   `json:"token"`
		FullToken string   `json:"full_token"`
		OldTokens []string `json:"old_tokens"`
		Installed *string  `json:"installed"`
	}
	if err := json.Unmarshal(raw, &casks); err != nil {
		return nil, fmt.Errorf("homebrew cask catalog identity output is malformed: %w", packages.ErrSnapshotIncomplete)
	}
	records := make([]*catalogRecord, 0, len(casks))
	for _, cask := range casks {
		if cask.Token == "" || cask.FullToken == "" {
			return nil, fmt.Errorf("homebrew cask catalog identity output is malformed: %w", packages.ErrSnapshotIncomplete)
		}
		if cask.Installed == nil || strings.TrimSpace(*cask.Installed) == "" {
			return nil, fmt.Errorf("homebrew cask catalog identity %s has no installed version: %w", cask.Token, packages.ErrSnapshotIncomplete)
		}
		record := &catalogRecord{
			canonical: cask.Token,
			fullName:  cask.FullToken,
			versions:  []string{strings.TrimSpace(*cask.Installed)},
		}
		record.aliases = append([]string(nil), cask.OldTokens...)
		records = append(records, record)
	}
	return records, nil
}

func formulaInstalledVersions(installed []struct {
	Version string `json:"version"`
}) []string {
	versions := make([]string, 0, len(installed))
	seen := map[string]bool{}
	for _, item := range installed {
		version := strings.TrimSpace(item.Version)
		if version == "" || version != item.Version || seen[version] {
			return nil
		}
		seen[version] = true
		versions = append(versions, version)
	}
	sort.Strings(versions)
	return versions
}

func versionsEqual(listVersions, catalogVersions []string) bool {
	left := append([]string(nil), listVersions...)
	right := append([]string(nil), catalogVersions...)
	sort.Strings(left)
	sort.Strings(right)
	return reflectVersionsEqual(left, right)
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
