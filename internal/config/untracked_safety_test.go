package config

import "testing"

func TestUntrackedPatternsCannotBlanketSource(t *testing.T) {
	for _, p := range []string{"*", "**", "?", "*/*", "*.go", "*.py", "*.js", "*.ts", "*.md", "src/*", "build/*", "agent-*.md", "*/"} {
		if validUntrackedPattern(p) {
			t.Errorf("broad source pattern %q admitted", p)
		}
	}
	for _, p := range []string{".agent-brief/", "agent-brief.md", "*.marker", "build/agent-brief.md"} {
		if !validUntrackedPattern(p) {
			t.Errorf("narrow artifact pattern %q refused", p)
		}
	}
}
