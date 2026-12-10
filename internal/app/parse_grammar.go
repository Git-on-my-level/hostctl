package app

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Flag arities declared by command-contract.json's flag_arity map.
const (
	// arityValue: the flag consumes the next argv word as its value.
	arityValue = "value"
	// aritySwitch: the flag stands alone.
	aritySwitch = "switch"
	// arityPerCommand: the arity depends on the command, and every command
	// that lists the flag declares it in its own flag_arity.
	arityPerCommand = "per_command"
)

// parseGrammar is the argv grammar Parse reads out of command-contract.json:
// which word sequences name a command, which tokens are flags and whether each
// consumes a value, and which flags each command accepts and requires. Parse
// owns only what the table cannot say — which Request field a flag's value
// lands in, and the wording of each refusal.
type parseGrammar struct {
	// commands maps a command's argv words, joined by NUL, to its name.
	commands map[string]string
	// arity maps every flag token to arityValue, aritySwitch or
	// arityPerCommand. A token absent here is not a flag.
	arity map[string]string
	// valueVerbs maps each per-command flag to the final argv word of every
	// command that declares it arityValue. The command is not known until the
	// flags have been read, so a per-command flag consumes a value when any
	// argv word is one of these verbs.
	valueVerbs map[string]map[string]bool
	allowed    map[string]map[string]bool
	required   map[string]map[string]bool
	// commandArity holds each command's declared arity for its per-command
	// flags.
	commandArity map[string]map[string]string
}

var (
	parseGrammarOnce  sync.Once
	parseGrammarValue parseGrammar
	parseGrammarErr   error
)

// loadParseGrammar reads the bundled contract once per process. The table is
// embedded in the binary, so a failure here is a build defect, and Parse
// refuses every argv rather than guessing a grammar.
func loadParseGrammar() (*parseGrammar, error) {
	parseGrammarOnce.Do(func() {
		table, err := loadContractTable()
		if err != nil {
			parseGrammarErr = err
			return
		}
		parseGrammarValue, parseGrammarErr = buildParseGrammar(table)
	})
	if parseGrammarErr != nil {
		return nil, parseGrammarErr
	}
	return &parseGrammarValue, nil
}

// buildParseGrammar validates the table's grammar facts and indexes them. It
// refuses any table the parser could read in more than one way.
func buildParseGrammar(table contractTable) (parseGrammar, error) {
	grammar := parseGrammar{
		commands:     map[string]string{},
		arity:        map[string]string{},
		valueVerbs:   map[string]map[string]bool{},
		allowed:      map[string]map[string]bool{},
		required:     map[string]map[string]bool{},
		commandArity: map[string]map[string]string{},
	}
	for flag, arity := range table.FlagArity {
		if !strings.HasPrefix(flag, "-") {
			return parseGrammar{}, fmt.Errorf("command contract declares arity for %q, which is not flag-shaped", flag)
		}
		switch arity {
		case arityValue, aritySwitch, arityPerCommand:
		default:
			return parseGrammar{}, fmt.Errorf("command contract declares unknown arity %q for %s", arity, flag)
		}
		grammar.arity[flag] = arity
	}
	switchVerbs := map[string]map[string]bool{}
	names := make([]string, 0, len(table.Commands))
	for name := range table.Commands {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		command := table.Commands[name]
		if len(command.Argv) == 0 {
			return parseGrammar{}, fmt.Errorf("command contract entry %s has no argv", name)
		}
		key := strings.Join(command.Argv, "\x00")
		if prior, ok := grammar.commands[key]; ok {
			return parseGrammar{}, fmt.Errorf("command contract entries %s and %s share argv %q", prior, name, strings.Join(command.Argv, " "))
		}
		grammar.commands[key] = name
		grammar.allowed[name] = map[string]bool{}
		grammar.required[name] = map[string]bool{}
		grammar.commandArity[name] = map[string]string{}
		for _, flag := range command.Flags {
			if _, ok := grammar.arity[flag]; !ok {
				return parseGrammar{}, fmt.Errorf("command contract entry %s lists %s, which has no flag_arity", name, flag)
			}
			grammar.allowed[name][flag] = true
		}
		for _, flag := range command.RequiredFlags {
			if !grammar.allowed[name][flag] {
				return parseGrammar{}, fmt.Errorf("command contract entry %s requires %s without listing it in flags", name, flag)
			}
			grammar.required[name][flag] = true
		}
		for flag, arity := range command.FlagArity {
			if grammar.arity[flag] != arityPerCommand || !grammar.allowed[name][flag] {
				return parseGrammar{}, fmt.Errorf("command contract entry %s declares its own arity for %s, which is not a per_command flag it lists", name, flag)
			}
			verb := command.Argv[len(command.Argv)-1]
			switch arity {
			case arityValue:
				if grammar.valueVerbs[flag] == nil {
					grammar.valueVerbs[flag] = map[string]bool{}
				}
				grammar.valueVerbs[flag][verb] = true
			case aritySwitch:
				if switchVerbs[flag] == nil {
					switchVerbs[flag] = map[string]bool{}
				}
				switchVerbs[flag][verb] = true
			default:
				return parseGrammar{}, fmt.Errorf("command contract entry %s declares arity %q for %s; a command must choose value or switch", name, arity, flag)
			}
			grammar.commandArity[name][flag] = arity
		}
		for flag := range grammar.allowed[name] {
			if grammar.arity[flag] == arityPerCommand && grammar.commandArity[name][flag] == "" {
				return parseGrammar{}, fmt.Errorf("command contract entry %s lists per_command flag %s without declaring its arity", name, flag)
			}
		}
	}
	for flag, verbs := range switchVerbs {
		for verb := range verbs {
			if grammar.valueVerbs[flag][verb] {
				return parseGrammar{}, fmt.Errorf("command contract makes %s both a value and a switch for commands ending in %q; the parser could not tell them apart", flag, verb)
			}
		}
	}
	return grammar, nil
}

// flagArity reports whether token is a flag and, if so, whether it consumes the
// next argv word in this argv.
func (g *parseGrammar) flagArity(token string, args []string) (isFlag, takesValue bool) {
	switch g.arity[token] {
	case arityValue:
		return true, true
	case aritySwitch:
		return true, false
	case arityPerCommand:
		for _, arg := range args {
			if g.valueVerbs[token][arg] {
				return true, true
			}
		}
		return true, false
	}
	return false, false
}

// command resolves the command words to a command name.
func (g *parseGrammar) command(words []string) (string, bool) {
	name, ok := g.commands[strings.Join(words, "\x00")]
	return name, ok
}

// allows reports whether command accepts flag in any arity.
func (g *parseGrammar) allows(command, flag string) bool {
	return g.allowed[command][flag]
}

// allowsAs reports whether command accepts a per-command flag in the given
// arity.
func (g *parseGrammar) allowsAs(command, flag, arity string) bool {
	return g.allowed[command][flag] && g.commandArity[command][flag] == arity
}

// requires reports whether command's table entry lists flag as mandatory.
func (g *parseGrammar) requires(command, flag string) bool {
	return g.required[command][flag]
}
