package app

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var updateParseGolden = flag.Bool("update-parse-golden", false, "rewrite testdata/parse-characterization.golden from the current parser")

// TestParseCharacterization pins Parse's observable behaviour — the Request it
// returns or the exact usage text it fails with — over a corpus generated from
// command-contract.json: every command, every declared and undeclared flag in
// several positions, missing and empty values, duplicates, global flags before,
// between and after the command words, pairs of flags on a representative
// command per family, and the documented rejected argv. The golden file was
// written by the hand-coded parser before Parse was driven from the contract,
// so any difference here is a behaviour change, not a refactor.
//
// Regenerate only for an intended behaviour change:
//
//	go test ./internal/app/ -run TestParseCharacterization -update-parse-golden
func TestParseCharacterization(t *testing.T) {
	table, err := loadContractTable()
	if err != nil {
		t.Fatal(err)
	}
	a := &App{}
	corpus := parseCharacterizationCorpus(table)

	// The usage block is identical in every argv parse failure. The golden
	// pins it verbatim once, on the bare-argv line, and abbreviates it after.
	_, bareErr := a.Parse([]string{})
	if bareErr == nil {
		t.Fatal("bare argv parsed")
	}
	usage := strings.TrimSuffix(bareErr.Error(), grammarHint(nil))

	var results []parseOutcome
	seen := map[string]bool{}
	for _, argv := range corpus {
		key := argvKey(argv)
		if seen[key] {
			continue
		}
		seen[key] = true
		request, err := a.Parse(argv)
		if err != nil {
			results = append(results, parseOutcome{argv: key, outcome: "ERR " + mustJSON(t, strings.ReplaceAll(err.Error(), usage, "<usage>"))})
			continue
		}
		results = append(results, parseOutcome{argv: key, outcome: "OK " + renderRequest(request)})
	}
	got := encodeParseGolden(mustJSON(t, usage), results)

	path := filepath.Join("testdata", "parse-characterization.golden")
	if *updateParseGolden {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (regenerate with -update-parse-golden only for an intended behaviour change): %v", err)
	}
	if bytes.Equal(data, got) {
		return
	}
	wantUsage, want, err := decodeParseGolden(data)
	if err != nil {
		t.Fatal(err)
	}
	if wantUsage != mustJSON(t, usage) {
		t.Errorf("usage text changed\n want: %s\n  got: %s", wantUsage, mustJSON(t, usage))
	}
	wantByArgv := map[string]string{}
	for _, result := range want {
		wantByArgv[result.argv] = result.outcome
	}
	failures := 0
	for _, result := range results {
		prior, ok := wantByArgv[result.argv]
		switch {
		case !ok:
			t.Errorf("argv not in golden: %s => %s", result.argv, result.outcome)
			failures++
		case prior != result.outcome:
			t.Errorf("behaviour changed for %s\n want: %s\n  got: %s", result.argv, prior, result.outcome)
			failures++
		}
		delete(wantByArgv, result.argv)
		if failures > 40 {
			t.Fatal("too many differences; stopping")
		}
	}
	for argv, outcome := range wantByArgv {
		t.Errorf("golden argv no longer in corpus: %s => %s", argv, outcome)
	}
	if !t.Failed() {
		t.Error("golden differs only in order or encoding; regenerate deliberately if the corpus changed")
	}
}

// TestParseCharacterizationCorpusCoversTheContract fails when the fixed token
// lists in parseCharacterizationCorpus fall behind the contract: every flag the
// table declares appears in some argv, and every command has at least one argv
// that parses to it. Without this a new command or flag is pinned only by its
// refusals.
func TestParseCharacterizationCorpusCoversTheContract(t *testing.T) {
	table, err := loadContractTable()
	if err != nil {
		t.Fatal(err)
	}
	a := &App{}
	tokens := map[string]bool{}
	accepted := map[string]bool{}
	for _, argv := range parseCharacterizationCorpus(table) {
		for _, token := range argv {
			tokens[token] = true
		}
		if request, err := a.Parse(argv); err == nil {
			accepted[request.Command] = true
		}
	}
	for flag := range table.FlagArity {
		if !tokens[flag] {
			t.Errorf("no corpus argv carries contract flag %s; add it to the token lists", flag)
		}
	}
	for name := range table.Commands {
		if !accepted[name] {
			t.Errorf("no corpus argv parses to contract command %s; give its required flags a value in requiredValue", name)
		}
	}
}

type parseOutcome struct {
	argv    string
	outcome string
}

// encodeParseGolden writes the usage block, then each distinct error message
// once as "E<n> <json>", then one "<argv>\t<OK request | E<n>>" line per case.
// Interning the messages keeps the file small enough to review.
func encodeParseGolden(usage string, results []parseOutcome) []byte {
	var out bytes.Buffer
	fmt.Fprintf(&out, "usage %s\n", usage)
	index := map[string]int{}
	var messages []string
	for _, result := range results {
		if strings.HasPrefix(result.outcome, "ERR ") {
			if _, ok := index[result.outcome]; !ok {
				index[result.outcome] = len(messages)
				messages = append(messages, result.outcome)
			}
		}
	}
	for i, message := range messages {
		fmt.Fprintf(&out, "E%d %s\n", i, strings.TrimPrefix(message, "ERR "))
	}
	for _, result := range results {
		outcome := result.outcome
		if n, ok := index[outcome]; ok {
			outcome = fmt.Sprintf("E%d", n)
		}
		fmt.Fprintf(&out, "%s\t%s\n", result.argv, outcome)
	}
	return out.Bytes()
}

func decodeParseGolden(data []byte) (string, []parseOutcome, error) {
	var usage string
	messages := map[string]string{}
	var results []parseOutcome
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if argv, outcome, ok := strings.Cut(line, "\t"); ok {
			if message, ok := messages[outcome]; ok {
				outcome = "ERR " + message
			}
			results = append(results, parseOutcome{argv: argv, outcome: outcome})
			continue
		}
		head, rest, _ := strings.Cut(line, " ")
		if head == "usage" {
			usage = rest
			continue
		}
		if !strings.HasPrefix(head, "E") {
			return "", nil, fmt.Errorf("malformed golden line %q", line)
		}
		messages[head] = rest
	}
	return usage, results, nil
}

// argvKey renders argv readably and unambiguously: bare tokens stay bare, and
// any token that is empty or holds a space, quote or control character is
// Go-quoted.
func argvKey(argv []string) string {
	if len(argv) == 0 {
		return "(empty)"
	}
	parts := make([]string, len(argv))
	for i, token := range argv {
		if token == "" || strings.ContainsAny(token, " \t\"\\\n") || token == "(empty)" {
			parts[i] = strconv.Quote(token)
		} else {
			parts[i] = token
		}
	}
	return strings.Join(parts, " ")
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(out.String(), "\n")
}

// renderRequest prints every non-zero Request field in declaration order, so a
// field that changes, appears or disappears changes the line.
func renderRequest(request Request) string {
	value := reflect.ValueOf(request)
	var parts []string
	for i := 0; i < value.NumField(); i++ {
		field := value.Field(i)
		if field.IsZero() {
			continue
		}
		var data bytes.Buffer
		encoder := json.NewEncoder(&data)
		encoder.SetEscapeHTML(false)
		_ = encoder.Encode(field.Interface())
		parts = append(parts, value.Type().Field(i).Name+"="+strings.TrimSuffix(data.String(), "\n"))
	}
	return strings.Join(parts, " ")
}

// parseCharacterizationCorpus is deterministic: it depends only on the
// contract table and the fixed token lists below.
func parseCharacterizationCorpus(table contractTable) [][]string {
	type item []string
	// Every flag token the parser has ever recognised, with a representative
	// value, plus values that probe validation (bad output mode, non-positive
	// byte counts, a value that is itself a verb) and tokens it never
	// recognised.
	items := []item{
		{"--config", "/cfg"}, {"--output", "text"}, {"--output", "json"}, {"--output", "yaml"}, {"--json"},
		{"--require", "class_plan.status=supported"}, {"--class", "cache"}, {"--remote", "/r.git"}, {"--ref", "main"},
		{"--topic", "storage"}, {"--code", "usage_error"}, {"--plan", "/p.json"}, {"--plan"}, {"--dry-run"},
		{"--operation", "install"}, {"--matched-set"}, {"--acknowledgement", "/ack.json"}, {"--owner", "agent"},
		{"--bytes", "1024"}, {"--bytes", "0"}, {"--bytes", "-5"}, {"--bytes", "ten"}, {"--overwrite"}, {"--attended"},
		{"--help"}, {"-h"}, {"--bogus"}, {"-x"}, {"--ref", "apply"}, {"--class", "reverse"}, {"--root", "/code"},
	}
	flags := []string{
		"--config", "--output", "--json", "--require", "--class", "--remote", "--ref", "--topic", "--code", "--plan",
		"--dry-run", "--operation", "--matched-set", "--acknowledgement", "--owner", "--bytes", "--overwrite",
		"--attended", "--help", "-h", "--bogus", "--root",
	}
	valueFlags := []string{"--config", "--output", "--require", "--class", "--remote", "--ref", "--topic", "--code", "--plan", "--operation", "--acknowledgement", "--owner", "--bytes", "--root"}
	globals := []item{{"--config", "/cfg"}, {"--output", "text"}, {"--json"}, {"--output", "json", "--json"}, {"--json", "--output", "text"}, {"--output", "text", "--json"}}
	requiredValue := map[string][]string{
		"--owner": {"--owner", "agent"}, "--bytes": {"--bytes", "1024"}, "--remote": {"--remote", "/r.git"},
		"--ref": {"--ref", "main"}, "--config": {"--config", "/cfg"}, "--code": {"--code", "usage_error"},
		"--plan": {"--plan", "/p.json"}, "--operation": {"--operation", "install"}, "--class": {"--class", "cache"}, "--root": {"--root", "/code"},
	}
	cat := func(parts ...[]string) []string {
		out := []string{}
		for _, part := range parts {
			out = append(out, part...)
		}
		return out
	}

	names := make([]string, 0, len(table.Commands))
	for name := range table.Commands {
		names = append(names, name)
	}
	sort.Strings(names)

	corpus := [][]string{{}}
	corpus = append(corpus, [][]string{{"--help"}, {"-h"}, {"help", "--help"}, {"extra"}, {"Version"}, {"secrets", "set", "--ref", "x", "s3cr3t"}, {"secrets", "-s3cr3t"}, {"secrets", "set", "-s3cr3t"}, {"schema", "storage"}, {"storage", "list"}, {"secrets", "list"}, {"bogus", "list"}, {"help", "bogus"}, {"help", "help"}, {"help", "storage", "--topic", "storage"}, {"--topic", "storage", "help", "storage"}}...)

	for _, name := range names {
		command := table.Commands[name]
		argv := command.Argv
		var required []string
		for _, flag := range command.RequiredFlags {
			required = append(required, requiredValue[flag]...)
		}
		corpus = append(corpus, argv, cat(argv, required), cat(required, argv), cat(argv, required, []string{"extra"}))
		if len(argv) > 1 {
			corpus = append(corpus, argv[:len(argv)-1], cat(argv[:len(argv)-1], required), argv[1:], cat(argv[1:], argv[:1], required))
		}
		for _, alias := range command.Aliases {
			corpus = append(corpus, alias.Argv, cat(alias.Argv, []string{"--topic", "x"}), cat([]string{"--config", "/cfg"}, alias.Argv), cat(alias.Argv, []string{"extra"}))
		}
		for _, it := range items {
			corpus = append(corpus, cat(argv, required, it), cat(argv, required, it, it), cat(argv, it))
		}
		for _, it := range globals {
			corpus = append(corpus, cat(it, argv, required), cat(argv, required, it))
			if len(argv) > 1 {
				corpus = append(corpus, cat(argv[:1], it, argv[1:], required))
			}
		}
		for _, flag := range flags {
			corpus = append(corpus, cat(argv, required, []string{flag}))
		}
		for _, flag := range valueFlags {
			corpus = append(corpus, cat(argv, required, []string{flag, ""}), cat([]string{flag}, argv, required))
		}
		// Drop each required flag in turn.
		for i := range command.RequiredFlags {
			var partial []string
			for j, flag := range command.RequiredFlags {
				if j != i {
					partial = append(partial, requiredValue[flag]...)
				}
			}
			corpus = append(corpus, cat(argv, partial))
		}
	}

	// One item per flag token for the pair section.
	var pairItems []item
	pairSeen := map[string]bool{}
	for _, it := range items {
		if !pairSeen[it[0]] {
			pairSeen[it[0]] = true
			pairItems = append(pairItems, it)
		}
	}

	// Pairs of flags on one command per family: these pin which check wins
	// when an argv breaks more than one rule.
	for _, name := range []string{
		"version", "help", "explain", "config.lint", "config.source.init", "config.source.update",
		"config.source.schedule.apply", "storage.apply", "storage.census", "secrets.set",
		"workspace.acquire", "supervisor.plan", "capabilities.storage", "storage.init",
	} {
		command, ok := table.Commands[name]
		if !ok {
			continue
		}
		for i := range pairItems {
			for j := i + 1; j < len(pairItems); j++ {
				corpus = append(corpus, cat(command.Argv, pairItems[i], pairItems[j]))
			}
		}
	}

	// Documented rejected argv.
	if rejected, ok := table.ArgvParseFailure["rejected_argv"].([]any); ok {
		for _, entry := range rejected {
			var argv []string
			for _, token := range entry.([]any) {
				argv = append(argv, token.(string))
			}
			corpus = append(corpus, argv)
		}
	}
	return corpus
}
