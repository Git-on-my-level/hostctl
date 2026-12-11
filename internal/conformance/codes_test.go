// Package conformance holds test-only checks that bind the shipped contract
// artifacts to the production source that has to honour them. It contains no
// production code and is never imported by the binary.
//
// codes_test.go enforces SPEC section 8: consumers key on stable codes, so the
// set of codes hostctl can emit must be exactly the set documented in
// internal/schema/json/codes.json. The check runs in both directions and fails
// closed on any code-producing site the walker cannot attribute.
package conformance

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/storage/apply"
)

const (
	kindError            = "error"
	kindWarning          = "warning"
	kindFinding          = "finding"
	kindConfigDiagnostic = "config_diagnostic"
	// next_action codes are envelope next_actions entries: a suggested command,
	// carrying the argv to run, appended to Envelope.NextActions.
	kindNextAction = "next_action"
	// refusal codes are apply-substrate plan refusals. They are enumerated by
	// internal/storage/apply.Codes() and checked against that enumerator in
	// TestApplyRefusalCodesAreRegistered, not by the AST walker: the package
	// emits them through named constants the walker's function-scoped
	// identifier resolution cannot see.
	kindRefusal      = "refusal"
	kindActionReason = "action_reason"
)

// registry mirrors internal/schema/json/codes.json.
type registry struct {
	SchemaVersion string                  `json:"schema_version"`
	Description   string                  `json:"description"`
	DynamicCodes  map[string]dynamicEntry `json:"dynamic_codes"`
	Codes         map[string]codeEntry    `json:"codes"`
}

type dynamicEntry struct {
	Site       string   `json:"site"`
	Match      string   `json:"match"`
	Pattern    string   `json:"pattern"`
	Forwarded  bool     `json:"forwarded"`
	Expansions []string `json:"expansions"`
}

type codeEntry struct {
	Kind        json.RawMessage `json:"kind"`
	Meaning     string          `json:"meaning"`
	Remediation string          `json:"remediation"`
}

// kinds accepts either a single kind string or an array of kinds.
func (e codeEntry) kinds() ([]string, error) {
	var single string
	if err := json.Unmarshal(e.Kind, &single); err == nil {
		return []string{single}, nil
	}
	var many []string
	if err := json.Unmarshal(e.Kind, &many); err != nil {
		return nil, fmt.Errorf("kind must be a string or an array of strings: %w", err)
	}
	if len(many) == 0 {
		return nil, fmt.Errorf("kind array must not be empty")
	}
	return many, nil
}

// emission is one extracted (code, kind) pair with the position that produced it.
type emission struct {
	code string
	kind string
	pos  string
}

// unresolved is an emission site whose code argument is not a string literal.
type unresolved struct {
	match string // "<relpath>#<func>#<callee>", the key a dynamic_codes entry must declare
	pos   string
}

// unattributed is a site that produced a code the walker could not assign a kind to.
type unattributed struct {
	code string
	pos  string
}

// helperArgs names the code-producing helper calls that are only recognised in
// the file that defines them, with the argument index carrying the code.
var helperArgs = map[string]map[string]int{
	filepath.Join("internal", "config", "identity.go"): {"diagnostic": 0},
	filepath.Join("internal", "config", "config.go"): {
		"diagnostic": 0, // diagnostic(code, message, path, value)
		"add":        0, // (*diagnosticCollector).add(code, message, path, value)
		"check":      1, // check(failed, code, message, path, value) closure in validateStorage
	},
	// validateStorage passes its check closure to the claims publisher validator.
	filepath.Join("internal", "config", "claims_publisher.go"): {"add": 0, "check": 1},
}

// helperKind is the kind produced by each recognised helper name.
var helperKind = map[string]string{"diagnostic": kindConfigDiagnostic, "add": kindConfigDiagnostic, "check": kindConfigDiagnostic}

// universalArgs names the envelope emission calls recognised in every file.
var universalArgs = map[string]int{
	"Fail": 1, // (*contract.Envelope).Fail(exit, code, message, details)
	"Warn": 0, // contract.Warn(code, message, details)
}

var universalKind = map[string]string{"Fail": kindError, "Warn": kindWarning}

// literalTypes names the struct literals that carry a code, and the package
// directory the type name is trusted in ("" means any file).
type literalSpec struct {
	kind string
	dir  string
}

var literalTypes = map[string]literalSpec{
	"Message":          {kind: "", dir: ""},                                               // envelope message; kind comes from the append target
	"ConfigDiagnostic": {kind: kindConfigDiagnostic, dir: ""},                             // contract.ConfigDiagnostic
	"Error":            {kind: kindError, dir: filepath.Join("internal", "configsource")}, // configsource.Error, surfaced by configSourceFailure
	"finding":          {kind: kindFinding, dir: filepath.Join("internal", "app")},        // storage doctor findings
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate this test file via runtime.Caller")
	}
	root, err := filepath.Abs(filepath.Join(filepath.Dir(file), "..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("repo root %s has no go.mod: %v", root, err)
	}
	return root
}

type extractor struct {
	root         string
	rel          string
	fset         *token.FileSet
	fn           *ast.FuncDecl
	handled      map[token.Pos]bool
	emissions    []emission
	unresolved   []unresolved
	unattributed []unattributed
}

func (x *extractor) pos(n ast.Node) string {
	p := x.fset.Position(n.Pos())
	return fmt.Sprintf("%s:%d", x.rel, p.Line)
}

func (x *extractor) fnName() string {
	if x.fn == nil {
		return "<file>"
	}
	return x.fn.Name.Name
}

// literalStrings resolves a code expression to the string literals it can carry.
// A literal resolves to itself; a local identifier resolves to every string
// literal assigned to that name inside the enclosing function, which is what
// makes the reassigned `code :=` doctor findings visible. Anything else is
// reported as unresolved so the caller can fail closed.
func (x *extractor) literalStrings(expr ast.Expr) ([]string, bool) {
	if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		value, err := unquote(lit.Value)
		if err != nil {
			return nil, false
		}
		return []string{value}, true
	}
	ident, ok := expr.(*ast.Ident)
	if !ok || x.fn == nil || x.fn.Body == nil {
		return nil, false
	}
	var values []string
	clean := true
	ast.Inspect(x.fn.Body, func(node ast.Node) bool {
		assign, ok := node.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != len(assign.Rhs) {
			return true
		}
		for i, lhs := range assign.Lhs {
			target, ok := lhs.(*ast.Ident)
			if !ok || target.Name != ident.Name {
				continue
			}
			lit, ok := assign.Rhs[i].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				clean = false
				continue
			}
			value, err := unquote(lit.Value)
			if err != nil {
				clean = false
				continue
			}
			values = append(values, value)
		}
		return true
	})
	if !clean || len(values) == 0 {
		return nil, false
	}
	return values, true
}

func unquote(quoted string) (string, error) {
	if len(quoted) < 2 {
		return "", fmt.Errorf("not a quoted string literal: %s", quoted)
	}
	if quoted[0] == '`' && quoted[len(quoted)-1] == '`' {
		return quoted[1 : len(quoted)-1], nil
	}
	var out string
	if err := json.Unmarshal([]byte(quoted), &out); err != nil {
		return "", err
	}
	return out, nil
}

func (x *extractor) record(expr ast.Expr, callee, kind string, node ast.Node) {
	values, ok := x.literalStrings(expr)
	if !ok {
		x.unresolved = append(x.unresolved, unresolved{
			match: fmt.Sprintf("%s#%s#%s", filepath.ToSlash(x.rel), x.fnName(), callee),
			pos:   x.pos(node),
		})
		return
	}
	for _, value := range values {
		if kind == "" {
			x.unattributed = append(x.unattributed, unattributed{code: value, pos: x.pos(node)})
			continue
		}
		x.emissions = append(x.emissions, emission{code: value, kind: kind, pos: x.pos(node)})
	}
}

// appendKind reports the envelope field an append() call targets, which is what
// distinguishes an error Message literal from a warning Message literal.
func appendKind(call *ast.CallExpr) string {
	ident, ok := call.Fun.(*ast.Ident)
	if !ok || ident.Name != "append" || len(call.Args) == 0 {
		return ""
	}
	selector, ok := call.Args[0].(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	switch selector.Sel.Name {
	case "Errors":
		return kindError
	case "Warnings":
		return kindWarning
	case "NextActions":
		return kindNextAction
	}
	return ""
}

func calleeName(expr ast.Expr) string {
	switch fun := expr.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}

func literalTypeName(expr ast.Expr) string {
	switch typ := expr.(type) {
	case *ast.Ident:
		return typ.Name
	case *ast.SelectorExpr:
		return typ.Sel.Name
	}
	return ""
}

func (x *extractor) inspect(node ast.Node, hint string) {
	ast.Inspect(node, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if kind := appendKind(call); kind != "" {
				for _, arg := range call.Args[1:] {
					x.inspect(arg, kind)
				}
				x.inspect(call.Args[0], hint)
				return false
			}
		}
		x.visit(n, hint)
		return true
	})
}

func (x *extractor) visit(n ast.Node, hint string) {
	switch node := n.(type) {
	case *ast.CallExpr:
		name := calleeName(node.Fun)
		if name == "" {
			return
		}
		if index, ok := universalArgs[name]; ok && len(node.Args) > index {
			// Fail is only ever a method on the envelope; a bare Fail(...) would
			// still be worth registering, so no receiver filtering is applied.
			x.record(node.Args[index], name, universalKind[name], node)
			return
		}
		if perFile, ok := helperArgs[x.rel]; ok {
			if index, ok := perFile[name]; ok && len(node.Args) > index {
				x.record(node.Args[index], name, helperKind[name], node)
			}
		}
	case *ast.CompositeLit:
		if node.Type == nil {
			// An element of a slice or map literal, whose type was elided. The
			// enclosing literal records it; anything left over is reported so an
			// elided code-carrying literal can never slip through unseen.
			if keyedCodeField(node) != nil && !x.handled[node.Pos()] {
				x.unattributed = append(x.unattributed, unattributed{code: "<elided literal type>", pos: x.pos(node)})
			}
			return
		}
		if name, spec, ok := trackedType(x.rel, elementType(node.Type)); ok {
			// []T{{Code: ...}} and map[K]T{k: {Code: ...}}: attribute the
			// elements whose type Go lets the author omit.
			for _, elt := range node.Elts {
				if kv, isKV := elt.(*ast.KeyValueExpr); isKV {
					elt = kv.Value
				}
				inner, isLit := elt.(*ast.CompositeLit)
				if !isLit || inner.Type != nil {
					continue
				}
				expr := codeField(inner)
				if expr == nil {
					continue
				}
				x.handled[inner.Pos()] = true
				kind := spec.kind
				if kind == "" {
					kind = hint
				}
				x.record(expr, name, kind, inner)
			}
			return
		}
		name, spec, ok := trackedType(x.rel, node.Type)
		if !ok {
			return
		}
		kind := spec.kind
		if kind == "" {
			kind = hint
		}
		if expr := codeField(node); expr != nil {
			x.record(expr, name, kind, node)
		}
	}
}

// elementType returns the element type of a slice or map type, or nil.
func elementType(expr ast.Expr) ast.Expr {
	switch typ := expr.(type) {
	case *ast.ArrayType:
		return typ.Elt
	case *ast.MapType:
		return typ.Value
	}
	return nil
}

func trackedType(rel string, expr ast.Expr) (string, literalSpec, bool) {
	if expr == nil {
		return "", literalSpec{}, false
	}
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	name := literalTypeName(expr)
	spec, ok := literalTypes[name]
	if !ok {
		return "", literalSpec{}, false
	}
	if spec.dir != "" && !strings.HasPrefix(rel, spec.dir+string(filepath.Separator)) {
		return "", literalSpec{}, false
	}
	return name, spec, true
}

// codeField returns the expression assigned to the code of a struct literal,
// handling both keyed literals (Code: "x") and the positional finding literal
// whose first field is the code.
func codeField(node *ast.CompositeLit) ast.Expr {
	if len(node.Elts) == 0 {
		return nil
	}
	if expr := keyedCodeField(node); expr != nil {
		return expr
	}
	if _, keyed := node.Elts[0].(*ast.KeyValueExpr); keyed {
		return nil
	}
	return node.Elts[0]
}

// keyedCodeField returns the value of an explicit `Code:` field, which is the
// only signal available for a composite literal whose type was elided.
func keyedCodeField(node *ast.CompositeLit) ast.Expr {
	for _, elt := range node.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Code" {
			return kv.Value
		}
	}
	return nil
}

func extract(t *testing.T, root string) *extractor {
	t.Helper()
	x := &extractor{root: root, fset: token.NewFileSet(), handled: map[token.Pos]bool{}}
	for _, dir := range []string{"internal", "cmd"} {
		base := filepath.Join(root, dir)
		if _, err := os.Stat(base); err != nil {
			continue
		}
		err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				// internal/storage/apply emits refusal codes through its own
				// exported enumerator, never through envelopes; it is checked by
				// TestApplyRefusalCodesAreRegistered instead of this walk.
				if filepath.Base(path) == "apply" && strings.Contains(path, filepath.Join("internal", "storage")) {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}
			file, parseErr := parser.ParseFile(x.fset, path, nil, 0)
			if parseErr != nil {
				return parseErr
			}
			x.rel = rel
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok {
					x.fn = fn
					x.inspect(fn, "")
					x.fn = nil
					continue
				}
				x.inspect(decl, "")
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", base, err)
		}
	}
	return x
}

func loadRegistry(t *testing.T, root string) registry {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "internal", "schema", "json", "codes.json"))
	if err != nil {
		t.Fatalf("read codes.json: %v", err)
	}
	var reg registry
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&reg); err != nil {
		t.Fatalf("decode codes.json: %v", err)
	}
	return reg
}

func TestCodeRegistryIsExhaustive(t *testing.T) {
	root := repoRoot(t)
	reg := loadRegistry(t, root)
	x := extract(t, root)

	if reg.SchemaVersion != "1.0" {
		t.Fatalf("codes.json schema_version = %q, want \"1.0\"", reg.SchemaVersion)
	}
	if len(reg.Codes) == 0 {
		t.Fatal("codes.json declares no codes")
	}
	for code, entry := range reg.Codes {
		if strings.TrimSpace(entry.Meaning) == "" {
			t.Errorf("codes.json: %s has an empty meaning", code)
		}
		if strings.TrimSpace(entry.Remediation) == "" {
			t.Errorf("codes.json: %s has an empty remediation", code)
		}
		kinds, err := entry.kinds()
		if err != nil {
			t.Errorf("codes.json: %s: %v", code, err)
			continue
		}
		for _, kind := range kinds {
			switch kind {
			case kindError, kindWarning, kindFinding, kindConfigDiagnostic, kindNextAction, kindRefusal, kindActionReason:
			default:
				t.Errorf("codes.json: %s has unknown kind %q", code, kind)
			}
		}
	}

	// Any site whose code is not a string literal must be declared in
	// dynamic_codes, or the registry cannot claim to be closed.
	declared := map[string]dynamicEntry{}
	for name, entry := range reg.DynamicCodes {
		if entry.Match == "" {
			t.Errorf("codes.json: dynamic_codes.%s has no match key", name)
			continue
		}
		if entry.Forwarded == (len(entry.Expansions) != 0) {
			t.Errorf("codes.json: dynamic_codes.%s must set either forwarded:true or a non-empty expansions list, not both or neither", name)
		}
		declared[entry.Match] = entry
	}
	seenDynamic := map[string]bool{}
	for _, site := range x.unresolved {
		entry, ok := declared[site.match]
		if !ok {
			t.Errorf("undocumented dynamic code construction at %s: add a dynamic_codes entry to internal/schema/json/codes.json with match %q, or make the code a string literal", site.pos, site.match)
			continue
		}
		seenDynamic[site.match] = true
		for _, expansion := range entry.Expansions {
			if _, ok := reg.Codes[expansion]; !ok {
				t.Errorf("dynamic expansion %q from %s is not registered in codes.json", expansion, site.pos)
			}
		}
	}
	for match := range declared {
		if !seenDynamic[match] {
			t.Errorf("codes.json declares dynamic site %q but no such dynamic construction exists in the source; remove the entry", match)
		}
	}

	for _, site := range x.unattributed {
		t.Errorf("code %q at %s could not be attributed to a kind: teach the walker how this site reaches the envelope", site.code, site.pos)
	}

	// Direction 1: every emitted code is registered with the right kind.
	extracted := map[string]map[string]string{} // code -> kind -> first position
	for _, e := range x.emissions {
		if extracted[e.code] == nil {
			extracted[e.code] = map[string]string{}
		}
		if _, ok := extracted[e.code][e.kind]; !ok {
			extracted[e.code][e.kind] = e.pos
		}
	}
	for _, code := range sortedKeys(extracted) {
		entry, ok := reg.Codes[code]
		if !ok {
			t.Errorf("code %q is emitted at %s but is missing from internal/schema/json/codes.json", code, anyValue(extracted[code]))
			continue
		}
		kinds, err := entry.kinds()
		if err != nil {
			continue
		}
		registered := map[string]bool{}
		for _, kind := range kinds {
			registered[kind] = true
		}
		for _, kind := range sortedKeys(extracted[code]) {
			if !registered[kind] {
				t.Errorf("code %q is emitted as kind %q at %s but codes.json registers it as %v", code, kind, extracted[code][kind], kinds)
			}
		}
		for _, kind := range kinds {
			if kind == kindRefusal || kind == kindActionReason {
				// Checked by the dedicated bidirectional enumerator tests
				// for apply refusals and judgment candidate skip codes.
				continue
			}
			if _, ok := extracted[code][kind]; !ok && !isDynamicExpansion(reg, code) {
				t.Errorf("codes.json registers %q with kind %q but no source site emits it with that kind", code, kind)
			}
		}
	}

	// Direction 2: every registered code is either emitted or a documented
	// dynamic expansion. Refusal-only codes are covered by their own enumerator
	// test instead of the walker.
	for _, code := range sortedKeys(reg.Codes) {
		if _, ok := extracted[code]; ok {
			continue
		}
		if isDynamicExpansion(reg, code) {
			continue
		}
		if kinds, err := reg.Codes[code].kinds(); err == nil && len(kinds) == 1 && (kinds[0] == kindRefusal || kinds[0] == kindActionReason) {
			continue
		}
		t.Errorf("codes.json registers %q but no production source site emits it; remove it or point dynamic_codes at the site that constructs it", code)
	}
}

// TestApplyRefusalCodesAreRegistered is the refusal-kind counterpart of the AST
// walk: internal/storage/apply enumerates its own refusal codes, and the
// registry must agree with that enumerator in both directions.
func TestApplyRefusalCodesAreRegistered(t *testing.T) {
	reg := loadRegistry(t, repoRoot(t))
	emitted := map[string]bool{}
	for _, code := range apply.Codes() {
		emitted[code] = true
		entry, ok := reg.Codes[code]
		if !ok {
			t.Errorf("apply.Codes() emits %q but codes.json does not register it", code)
			continue
		}
		kinds, err := entry.kinds()
		if err != nil {
			t.Errorf("codes.json: %s: %v", code, err)
			continue
		}
		if len(kinds) != 1 || kinds[0] != kindRefusal {
			t.Errorf("codes.json registers %q with kinds %v, want exactly [%q]", code, kinds, kindRefusal)
		}
	}
	for _, code := range sortedKeys(reg.Codes) {
		kinds, err := reg.Codes[code].kinds()
		if err != nil {
			continue
		}
		for _, kind := range kinds {
			if kind == kindRefusal && !emitted[code] {
				t.Errorf("codes.json registers %q as a refusal but apply.Codes() does not enumerate it", code)
			}
		}
	}
}

func isDynamicExpansion(reg registry, code string) bool {
	for _, entry := range reg.DynamicCodes {
		for _, expansion := range entry.Expansions {
			if expansion == code {
				return true
			}
		}
	}
	return false
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func anyValue(m map[string]string) string {
	for _, key := range sortedKeys(m) {
		return m[key]
	}
	return "<unknown>"
}

// Judgment and recovery reasons travel inside action/journal details rather
// than Message.Code. Pin their enumerator and registry in both directions too.
func TestActionReasonCodesAreRegistered(t *testing.T) {
	reg := loadRegistry(t, repoRoot(t))
	emitted := map[string]bool{}
	for _, code := range apply.ActionReasonCodes() {
		emitted[code] = true
		entry, ok := reg.Codes[code]
		if !ok {
			t.Errorf("unregistered action reason %q", code)
			continue
		}
		kinds, err := entry.kinds()
		if err != nil || len(kinds) != 1 || kinds[0] != kindActionReason {
			t.Errorf("action reason %q kinds=%v err=%v", code, kinds, err)
		}
	}
	for code, entry := range reg.Codes {
		kinds, _ := entry.kinds()
		for _, kind := range kinds {
			if kind == kindActionReason && !emitted[code] {
				t.Errorf("unemitted action reason %q", code)
			}
		}
	}
}
