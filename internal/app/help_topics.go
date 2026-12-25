package app

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/Git-on-my-level/hostctl/internal/contract"
)

// asksForHelp reports whether argv carries --help or -h anywhere. Asking never
// acts, so this wins over every other token, even one a value flag would read.
func asksForHelp(args []string) bool {
	for _, arg := range args {
		if arg == "--help" || arg == "-h" {
			return true
		}
	}
	return false
}

// words returns argv without its flags and their values: the command as typed.
// Tokens that look like flags but are not declared are dropped too.
func (g *parseGrammar) words(args []string) []string {
	var words []string
	for i := 0; i < len(args); i++ {
		isFlag, takesValue := g.flagArity(args[i], args)
		switch {
		case isFlag && takesValue && i+1 < len(args) && !asksForHelp(args[i+1:i+2]):
			i++
		case isFlag, strings.HasPrefix(args[i], "-"):
		default:
			words = append(words, args[i])
		}
	}
	return words
}

// helpRequest turns an argv that asks for help into a help request for the
// command or family it names.
func (g *parseGrammar) helpRequest(args []string) (Request, error) {
	words := g.words(args)
	if len(words) > 0 && words[0] == "help" {
		words = words[1:]
	}
	request := Request{Command: "help", Topic: strings.Join(words, "."), Output: "text"}
	if len(words) > 0 && !g.isTopic(words) {
		return Request{}, unknownCommand(words)
	}
	for i, arg := range args {
		switch {
		case arg == "--json", arg == "--output" && i+1 < len(args) && args[i+1] == "json":
			request.Output = "json"
		case arg == "--all":
			request.All = true
		}
	}
	return request, nil
}

// isTopic reports whether words name a command or a family of commands.
func (g *parseGrammar) isTopic(words []string) bool {
	key := strings.Join(words, "\x00")
	for command := range g.commands {
		if command == key || strings.HasPrefix(command, key+"\x00") {
			return true
		}
	}
	return false
}

func (g *parseGrammar) positionalHelpTopic(positionals []string) (string, bool) {
	if len(positionals) < 2 || positionals[0] != "help" || !g.isTopic(positionals[1:]) {
		return "", false
	}
	return strings.Join(positionals[1:], "."), true
}

// unknownCommand names the token that was not understood. After `secrets` it
// never echoes a flag-shaped or trailing token, because that may be a secret
// value passed on argv by mistake instead of stdin.
func unknownCommand(positionals []string) error {
	var words []string
	unknownFlag := ""
	for _, token := range positionals {
		if !strings.HasPrefix(token, "-") {
			words = append(words, token)
		} else if unknownFlag == "" {
			unknownFlag = token
		}
	}
	secrets := len(words) > 0 && words[0] == "secrets"
	switch {
	case unknownFlag != "" && secrets:
		return fmt.Errorf("unknown flag for secrets command")
	case unknownFlag != "":
		return fmt.Errorf("unknown flag %s", strconv.Quote(unknownFlag))
	case len(words) == 0:
		return fmt.Errorf("no command given")
	case secrets && len(words) > 2:
		return fmt.Errorf("unexpected argument after %s", strconv.Quote(strings.Join(words[:2], " ")))
	}
	return fmt.Errorf("unknown command %s", strconv.Quote(strings.Join(words, " ")))
}

// usageNext is the one command to try after a usage error: the sibling verb
// when the mistake is a known one, otherwise help for the longest command
// prefix that was understood.
func usageNext(args []string) string {
	grammar, err := loadParseGrammar()
	if err != nil {
		return "hostctl version"
	}
	words := grammar.words(args)
	if len(words) == 2 && words[1] == "list" && grammar.isTopic([]string{words[0], "inventory"}) {
		return "hostctl " + words[0] + " inventory"
	}
	if len(words) > 1 && (words[0] == "help" || words[0] == "schema") && grammar.isTopic(words[1:2]) {
		words = words[1:]
	}
	for n := len(words); n > 0; n-- {
		if grammar.isTopic(words[:n]) {
			return "hostctl " + strings.Join(words[:n], " ") + " --help"
		}
	}
	return "hostctl --help"
}

// ------------------------------------------------------------ structured help

// runHelp answers `help --json`: the entries of one topic, the whole catalog
// with --all, and otherwise only the command names.
func runHelp(request Request, envelope contract.Envelope) (contract.Envelope, int) {
	table, err := loadContractTable()
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "schema_bundle_unavailable", "the bundled command contract could not be read", map[string]any{"error": err.Error()})
	}
	names := table.topicCommands(request.Topic)
	if len(names) == 0 {
		return envelope, envelope.Fail(contract.ExitUsage, "usage_error", "unknown help topic", map[string]any{"topic": request.Topic})
	}
	result := map[string]any{"contract_schema_version": table.SchemaVersion}
	if request.Topic == "" && !request.All {
		commands := make([]string, len(names))
		for i, name := range names {
			commands[i] = strings.Join(table.Commands[name].Argv, " ")
		}
		result["command_names"] = commands
		result["catalog"] = "hostctl help --all --json"
	} else {
		commands := make([]helpCommand, len(names))
		for i, name := range names {
			commands[i] = helpCommand{Name: name, tableCommand: table.Commands[name]}
		}
		result["commands"] = commands
	}
	if request.Topic != "" {
		result["topic"] = request.Topic
	} else if request.All {
		result["global_flags"] = table.GlobalFlags
		result["flag_arity"] = table.FlagArity
		result["exit_codes"] = exitTable()
		result["argv_parse_failure"] = table.ArgvParseFailure
		result["output_text"] = table.OutputText
	}
	envelope.Result = result
	return envelope, contract.ExitOK
}

// topicCommands lists the commands under a dotted path; "" is all of them.
func (t contractTable) topicCommands(topic string) []string {
	var names []string
	for _, name := range sortedNames(t.Commands) {
		if topic == "" || name == topic || strings.HasPrefix(name, topic+".") {
			names = append(names, name)
		}
	}
	return names
}

// ------------------------------------------------------------- plain-text help

const rootHelpHead = `hostctl: evidence-gated maintenance for one host

usage: hostctl <command> [flags]

Core:
  context              host identity, config source, locks, prescriptions
  doctor               every subsystem's read-only doctor, worst verdict
  CLASS status         counts plus rows needing attention (--all: every row)
  storage plan         freeze a cleanup plan; deletes nothing
  storage apply        execute one frozen plan
  explain --code CODE  meaning and remediation of any code

Commands:
`

const rootHelpTail = `
Global flags:
  --config DIR         host prescription root (most commands)
  --output json|text   compact JSON is the default; --json is the same as json
  --verbose            the complete envelope: provenance, nulls, error details
  --version, --help    identity, or help for the command before it

Results go to stdout. A failure writes only to stderr, error line last.
Exit: 0 ok, 1 usage, 2 refused, 3 partial, 4 config, 5 operational.
Next: hostctl COMMAND --help, or hostctl help --all --json for the catalog.
`

// HelpText renders plain-text help from the command table: the root page, a
// family's verbs, or one command.
func HelpText(request Request) (string, bool) {
	table, err := loadContractTable()
	if err != nil {
		return "", false
	}
	names := table.topicCommands(request.Topic)
	if len(names) == 0 {
		return "", false
	}
	if command, ok := table.Commands[request.Topic]; ok {
		return table.leafHelp(request.Topic, command), true
	}
	var out strings.Builder
	switch {
	case request.All || request.Topic != "":
		title := "hostctl " + strings.ReplaceAll(request.Topic, ".", " ")
		fmt.Fprintf(&out, "usage: %s <command> [flags]\n\n", strings.TrimSpace(title))
		for _, name := range names {
			fmt.Fprintf(&out, "  %-29s %s\n", strings.Join(table.Commands[name].Argv, " "), table.Commands[name].Summary)
		}
		out.WriteString("\nAdd --help to any command for its flags and an example.\n")
	default:
		out.WriteString(rootHelpHead)
		families := map[string][]string{}
		for _, name := range names {
			argv := table.Commands[name].Argv
			family := argv[0]
			if len(argv) == 1 {
				family = "global"
			}
			families[family] = append(families[family], strings.Join(argv[min(1, len(argv)-1):], " "))
		}
		for _, family := range sortedNames(families) {
			fmt.Fprintf(&out, "  %-14s %s\n", family+":", strings.Join(families[family], " | "))
		}
		out.WriteString(rootHelpTail)
	}
	return out.String(), true
}

// flagDoc is a flag's metavariable, the value its example uses, and one line of
// meaning. A switch has no metavariable.
type flagDoc struct{ metavar, example, text string }

var flagDocs = map[string]flagDoc{
	"--config":          {"DIR", "/etc/hostctl", "host prescription root; default is the managed source"},
	"--require":         {"EXPR", "class_plan.status=supported", "refuse unless this capability matches; repeatable"},
	"--class":           {"NAME", "caches", "only this storage class"},
	"--remote":          {"URL", "git@example.com:config.git", "git remote of the config repository"},
	"--ref":             {"NAME", "main", "git ref, secret reference or workspace reference"},
	"--topic":           {"PATH", "storage.plan", "command or family, joined by dots"},
	"--code":            {"CODE", "config_not_ready", "code to explain"},
	"--plan":            {"PATH", "plan.json", "the frozen plan document to use"},
	"--dry-run":         {"", "", "re-check the plan without changing anything"},
	"--operation":       {"OP", "install", "install, enable, disable, remove, ..."},
	"--matched-set":     {"", "", "include every matched candidate path"},
	"--acknowledgement": {"PATH", "sheet.json", "signed review sheet; repeatable, one per class"},
	"--owner":           {"ID", "agent-1", "identity that holds the reservation"},
	"--bytes":           {"N", "1073741824", "bytes to reserve"},
	"--overwrite":       {"", "", "replace a value that already exists"},
	"--attended":        {"", "", "assert that a person is present"},
	"--root":            {"DIR", "/srv/code", "directory holding checkouts; repeatable"},
	"--all":             {"", "", "every row, not only those needing attention"},
	"--service":         {"NAME", "api", "one service, with inspection and recovery argv"},
}

func (t contractTable) leafHelp(name string, command tableCommand) string {
	words := "hostctl " + strings.Join(command.Argv, " ")
	usage, example := words, words
	var lines []string
	required := map[string]bool{}
	for _, flag := range command.RequiredFlags {
		required[flag] = true
	}
	flags := append([]string{}, command.Flags...)
	sort.SliceStable(flags, func(i, j int) bool { return required[flags[i]] && !required[flags[j]] })
	for _, flag := range flags {
		doc := flagDocs[flag]
		if command.FlagArity[flag] == aritySwitch {
			doc = flagDoc{text: "show what would be done, without doing it"}
		}
		if name == "help" && flag == "--all" {
			doc.text = "every command; add --json for the full catalog"
		}
		spelled := strings.TrimSpace(flag + " " + doc.metavar)
		if required[flag] {
			usage += " " + spelled
			example += " " + flag + " " + doc.example
		} else {
			usage += " [" + spelled + "]"
		}
		lines = append(lines, fmt.Sprintf("  %-22s %s\n", spelled, doc.text))
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%s\n\nusage: %s\nexample: %s\neffect: %s\n", command.Summary, usage, example, command.SideEffectClass)
	if len(lines) > 0 {
		fmt.Fprintf(&out, "\nflags:\n%s", strings.Join(lines, ""))
	}
	return out.String()
}
