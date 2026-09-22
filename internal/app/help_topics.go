package app

import "strings"

func positionalHelpTopic(argv []string) (string, bool) {
	if len(argv) < 2 || argv[0] != "help" {
		return "", false
	}
	table, err := loadContractTable()
	if err != nil {
		return "", false
	}
	for _, alias := range table.Commands["help"].Aliases {
		if strings.Join(argv, "\x00") == strings.Join(alias.Argv, "\x00") {
			return alias.Topic, true
		}
	}
	return "", false
}

func grammarHint(argv []string) string {
	if len(argv) == 0 {
		return "\nUse `hostctl help` for structured command discovery."
	}
	family := argv[0]
	if family == "schema" && len(argv) > 1 {
		return "\nUse `hostctl schema` for bundled schemas, or `hostctl help " + argv[1] + "` for commands."
	}
	table, err := loadContractTable()
	if err != nil {
		return ""
	}
	if len(argv) == 2 && argv[1] == "list" {
		if _, ok := table.Commands[family+".inventory"]; ok {
			return "\nUse `hostctl " + family + " inventory`; see `hostctl help " + family + "`."
		}
	}
	for name := range table.Commands {
		if strings.HasPrefix(name, family+".") {
			return "\nUse `hostctl help " + family + "` for this command family."
		}
	}
	return "\nUse `hostctl help` for structured command discovery."
}
