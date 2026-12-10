package app

import (
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func loadTestGrammar(t *testing.T) (contractTable, *parseGrammar) {
	t.Helper()
	table, err := loadContractTable()
	if err != nil {
		t.Fatal(err)
	}
	grammar, err := loadParseGrammar()
	if err != nil {
		t.Fatal(err)
	}
	return table, grammar
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func compareSets(t *testing.T, what string, got, want map[string]bool) {
	t.Helper()
	for key := range want {
		if !got[key] {
			t.Errorf("%s: %q is missing", what, key)
		}
	}
	for key := range got {
		if !want[key] {
			t.Errorf("%s: %q is extra", what, key)
		}
	}
}

func parseAppFile(t *testing.T, name string) *ast.File {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func findFunc(t *testing.T, file *ast.File, name string) *ast.FuncDecl {
	t.Helper()
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == name {
			return fn
		}
	}
	t.Fatalf("function %s not found", name)
	return nil
}

// switchCaseLiterals returns the string literals in the case clauses of every
// switch in fn whose tag is the expression tag (for example "flag" or
// "request.Command"), and whether one of those switches has a default clause.
func switchCaseLiterals(t *testing.T, fn *ast.FuncDecl, tag string) (map[string]bool, bool) {
	t.Helper()
	literals := map[string]bool{}
	hasDefault := false
	found := false
	ast.Inspect(fn, func(node ast.Node) bool {
		sw, ok := node.(*ast.SwitchStmt)
		if !ok || sw.Tag == nil || exprString(sw.Tag) != tag {
			return true
		}
		found = true
		for _, stmt := range sw.Body.List {
			clause := stmt.(*ast.CaseClause)
			if clause.List == nil {
				hasDefault = true
			}
			for _, expr := range clause.List {
				lit, ok := expr.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					t.Fatalf("%s: switch %s has a non-literal case; this test cannot read it", fn.Name.Name, tag)
				}
				value, _ := strconv.Unquote(lit.Value)
				literals[value] = true
			}
		}
		return true
	})
	if !found {
		t.Fatalf("%s has no switch on %s", fn.Name.Name, tag)
	}
	return literals, hasDefault
}

func exprString(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return exprString(e.X) + "." + e.Sel.Name
	}
	return ""
}

// TestParseFlagFieldsMatchContractArity: every token the table declares a flag
// has a Request field in Parse, and Parse has no field for a token the table
// does not declare (such a case would be unreachable, because the table alone
// decides what is a flag).
func TestParseFlagFieldsMatchContractArity(t *testing.T) {
	table, _ := loadTestGrammar(t)
	cases, hasDefault := switchCaseLiterals(t, findFunc(t, parseAppFile(t, "app.go"), "Parse"), "flag")
	if !hasDefault {
		t.Error("Parse's flag switch has no default refusal")
	}
	want := map[string]bool{}
	for flag := range table.FlagArity {
		want[flag] = true
	}
	compareSets(t, "Parse flag cases against contract flag_arity", cases, want)
}

// TestDispatchMatchesContractCommands: every command in the table has a
// handler, and no handler serves a command the table does not declare. Run
// routes config.source.* to runConfigSource and config.source.schedule.* on to
// runConfigSourceSchedule by prefix, so each switch may only hold its own
// prefix.
func TestDispatchMatchesContractCommands(t *testing.T) {
	table, _ := loadTestGrammar(t)
	app := parseAppFile(t, "app.go")
	schedule := parseAppFile(t, "config_source_schedule.go")
	type dispatcher struct {
		fn     *ast.FuncDecl
		accept func(string) bool
	}
	dispatchers := []dispatcher{
		{findFunc(t, app, "run"), func(name string) bool { return !strings.HasPrefix(name, "config.source.") }},
		{findFunc(t, app, "runConfigSource"), func(name string) bool {
			return strings.HasPrefix(name, "config.source.") && !strings.HasPrefix(name, "config.source.schedule.")
		}},
		{findFunc(t, schedule, "runConfigSourceSchedule"), func(name string) bool { return strings.HasPrefix(name, "config.source.schedule.") }},
	}
	handled := map[string]bool{}
	for _, d := range dispatchers {
		cases, hasDefault := switchCaseLiterals(t, d.fn, "request.Command")
		if !hasDefault {
			t.Errorf("%s has no default refusal for an unhandled command", d.fn.Name.Name)
		}
		for name := range cases {
			if !d.accept(name) {
				t.Errorf("%s handles %q, which Run never routes to it", d.fn.Name.Name, name)
			}
			if handled[name] {
				t.Errorf("%q is handled twice", name)
			}
			handled[name] = true
		}
	}
	want := map[string]bool{}
	for name := range table.Commands {
		want[name] = true
	}
	compareSets(t, "dispatched commands against the contract table", handled, want)
}

func flagArgs(grammar *parseGrammar, command, flag string) []string {
	values := map[string]string{
		"--config": "/cfg", "--require": "class_plan.status=supported", "--class": "cache", "--remote": "/r.git",
		"--ref": "main", "--topic": "storage", "--code": "usage_error", "--plan": "/p.json", "--operation": "install",
		"--acknowledgement": "/ack.json", "--owner": "agent", "--bytes": "1024", "--output": "json", "--root": "/code",
	}
	switch grammar.arity[flag] {
	case aritySwitch:
		return []string{flag}
	case arityPerCommand:
		if grammar.commandArity[command][flag] == aritySwitch {
			return []string{flag}
		}
	}
	return []string{flag, values[flag]}
}

func requiredArgs(grammar *parseGrammar, command string, except string) []string {
	var args []string
	for _, flag := range sortedKeys(grammar.required[command]) {
		if flag != except {
			args = append(args, flagArgs(grammar, command, flag)...)
		}
	}
	return args
}

// TestParseEnforcesContractFlagTable: for every command, every flag the table
// lists is accepted, every required flag is enforced, and every flag it does
// not list is refused. The one recorded divergence is that Parse accepts
// --config for help and explain, which the table does not list for them.
func TestParseEnforcesContractFlagTable(t *testing.T) {
	table, grammar := loadTestGrammar(t)
	a := &App{}
	knownDivergence := map[string]bool{"help --config": true, "explain --config": true}
	for _, name := range sortedKeys(table.Commands) {
		argv := table.Commands[name].Argv
		base := append(append([]string{}, argv...), requiredArgs(grammar, name, "")...)
		if request, err := a.Parse(base); err != nil || request.Command != name {
			t.Errorf("%v: %+v %v", base, request, err)
			continue
		}
		for _, flag := range sortedKeys(grammar.arity) {
			if flag == "--output" || flag == "--json" || grammar.required[name][flag] {
				continue
			}
			full := append(append([]string{}, base...), flagArgs(grammar, name, flag)...)
			_, err := a.Parse(full)
			switch {
			case grammar.allows(name, flag) && err != nil:
				t.Errorf("%v: table lists %s for %s, Parse refuses it: %v", full, flag, name, err)
			case !grammar.allows(name, flag) && err == nil && !knownDivergence[strings.Join(argv, " ")+" "+flag]:
				t.Errorf("%v: table does not list %s for %s, Parse accepts it", full, flag, name)
			}
		}
		for _, flag := range sortedKeys(grammar.required[name]) {
			partial := append(append([]string{}, argv...), requiredArgs(grammar, name, flag)...)
			if _, err := a.Parse(partial); err == nil {
				t.Errorf("%v: table requires %s for %s, Parse accepts its absence", partial, flag, name)
			}
		}
	}
}

// TestParseRefusalsNameTheContractCommands keeps the hand-written "valid only
// for ..." refusals truthful: each names exactly the commands the table lets
// that flag appear on.
func TestParseRefusalsNameTheContractCommands(t *testing.T) {
	_, grammar := loadTestGrammar(t)
	a := &App{}
	cases := []struct {
		flag  string
		argv  []string
		arity string
		named []string // for refusals that summarise rather than list
	}{
		{flag: "--owner", argv: []string{"version", "--owner", "x"}, named: []string{"workspace.acquire", "workspace.renew", "workspace.release"}},
		{flag: "--bytes", argv: []string{"version", "--bytes", "1"}},
		{flag: "--require", argv: []string{"version", "--require", "x"}},
		{flag: "--class", argv: []string{"version", "--class", "x"}},
		{flag: "--acknowledgement", argv: []string{"version", "--acknowledgement", "x"}},
		{flag: "--matched-set", argv: []string{"version", "--matched-set"}},
		{flag: "--overwrite", argv: []string{"version", "--overwrite"}},
		{flag: "--attended", argv: []string{"version", "--attended"}},
		{flag: "--plan", arity: arityValue, argv: []string{"config", "source", "schedule", "plan", "--operation", "apply", "--plan", "x"}},
		{flag: "--operation", argv: []string{"version", "--operation", "x"}},
		{flag: "--dry-run", argv: []string{"version", "--dry-run"}},
		{flag: "--plan", arity: aritySwitch, argv: []string{"version", "--plan"}},
		{flag: "--root", argv: []string{"version", "--root", "x"}},
		{flag: "--topic", argv: []string{"version", "--topic", "x"}},
		{flag: "--code", argv: []string{"version", "--code", "x"}},
	}
	only := regexp.MustCompile(` only for (.*)$`)
	for _, c := range cases {
		want := map[string]bool{}
		for command := range grammar.allowed {
			if grammar.allows(command, c.flag) && (c.arity == "" || grammar.commandArity[command][c.flag] == c.arity) {
				want[command] = true
			}
		}
		_, err := a.Parse(c.argv)
		if err == nil {
			t.Errorf("%v parsed", c.argv)
			continue
		}
		named := map[string]bool{}
		if c.named != nil {
			for _, command := range c.named {
				named[command] = true
			}
		} else {
			match := only.FindStringSubmatch(err.Error())
			if match == nil {
				t.Errorf("%v: refusal %q does not list commands", c.argv, err)
				continue
			}
			list := strings.NewReplacer(", and ", ", ", ", or ", ", ", " or ", ", ", " and ", ", ").Replace(match[1])
			for _, words := range strings.Split(list, ", ") {
				named[strings.ReplaceAll(words, " ", ".")] = true
			}
		}
		compareSets(t, "refusal "+strconv.Quote(err.Error())+" against the table", named, want)
	}
}

// TestUsageTextNamesEveryContractCommand holds the hand-grouped usage block to
// the table: every command's words appear on its family's line, and every word
// on a line belongs to a command of that family.
func TestUsageTextNamesEveryContractCommand(t *testing.T) {
	table, _ := loadTestGrammar(t)
	lines := map[string]map[string]bool{}
	word := regexp.MustCompile(`[a-z][a-z-]*`)
	for _, line := range strings.Split(usageText, "\n")[1:] {
		family, body, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		lines[family] = map[string]bool{}
		for _, w := range word.FindAllString(body, -1) {
			lines[family][w] = true
		}
	}
	used := map[string]map[string]bool{}
	for _, name := range sortedKeys(table.Commands) {
		argv := table.Commands[name].Argv
		family := argv[0]
		if len(argv) == 1 {
			family = "global"
		}
		if lines[family] == nil {
			t.Errorf("usage has no line for %s (command %s)", family, name)
			continue
		}
		if used[family] == nil {
			used[family] = map[string]bool{}
		}
		for _, w := range argv {
			if !lines[family][w] {
				t.Errorf("usage line %s does not name %q of %s", family, w, name)
			}
			used[family][w] = true
		}
	}
	for family, words := range lines {
		for w := range words {
			if !used[family][w] && w != "code" {
				t.Errorf("usage line %s names %q, which no command in that family has", family, w)
			}
		}
	}
}

func TestBuildParseGrammarRefusesAmbiguousTables(t *testing.T) {
	base := func() contractTable {
		return contractTable{
			FlagArity: map[string]string{"--plan": arityPerCommand, "--class": arityValue},
			Commands: map[string]tableCommand{
				"storage.apply":      {Argv: []string{"storage", "apply"}, Flags: []string{"--plan", "--class"}, RequiredFlags: []string{"--plan"}, FlagArity: map[string]string{"--plan": arityValue}},
				"config.source.init": {Argv: []string{"config", "source", "init"}, Flags: []string{"--plan"}, FlagArity: map[string]string{"--plan": aritySwitch}},
			},
		}
	}
	if _, err := buildParseGrammar(base()); err != nil {
		t.Fatalf("valid table refused: %v", err)
	}
	for name, mutate := range map[string]func(*contractTable){
		"unknown arity":      func(c *contractTable) { c.FlagArity["--class"] = "maybe" },
		"flag without arity": func(c *contractTable) { delete(c.FlagArity, "--class") },
		"non-flag arity":     func(c *contractTable) { c.FlagArity["class"] = arityValue },
		"duplicate argv":     func(c *contractTable) { c.Commands["storage.copy"] = tableCommand{Argv: []string{"storage", "apply"}} },
		"required but not listed": func(c *contractTable) {
			c.Commands["x"] = tableCommand{Argv: []string{"x"}, RequiredFlags: []string{"--class"}}
		},
		"per-command undeclared": func(c *contractTable) { c.Commands["y"] = tableCommand{Argv: []string{"y"}, Flags: []string{"--plan"}} },
		"override of fixed arity": func(c *contractTable) {
			c.Commands["z"] = tableCommand{Argv: []string{"z"}, Flags: []string{"--class"}, FlagArity: map[string]string{"--class": aritySwitch}}
		},
		"per_command as own arity": func(c *contractTable) {
			c.Commands["w"] = tableCommand{Argv: []string{"w"}, Flags: []string{"--plan"}, FlagArity: map[string]string{"--plan": arityPerCommand}}
		},
		"empty argv": func(c *contractTable) { c.Commands["v"] = tableCommand{} },
		"ambiguous verb": func(c *contractTable) {
			c.Commands["config.source.apply"] = tableCommand{Argv: []string{"config", "source", "apply"}, Flags: []string{"--plan"}, FlagArity: map[string]string{"--plan": aritySwitch}}
		},
	} {
		table := base()
		mutate(&table)
		if _, err := buildParseGrammar(table); err == nil {
			t.Errorf("%s: table accepted", name)
		}
	}
}
