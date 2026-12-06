package app

import (
	"hostctl/internal/contract"
	"strings"
	"testing"
)

func TestConsumerHelpJourneys(t *testing.T) {
	a := New()
	for _, argv := range [][]string{{"help", "config"}, {"help", "config", "source"}, {"help", "secrets"}, {"help", "storage", "activity"}, {"help", "--topic", "config.source"}} {
		request, err := a.Parse(argv)
		if err != nil {
			t.Fatal(argv, err)
		}
		env, exit := runHelp(request, contract.Envelope{})
		if exit != 0 || len(env.Result.(map[string]any)["commands"].([]helpCommand)) == 0 {
			t.Fatalf("%v: %+v", argv, env)
		}
	}
	for _, argv := range [][]string{{"help", "config", "--topic", "secrets"}, {"help", "config", "nonsense"}, {"secrets", "list"}, {"schema", "secrets"}} {
		if _, err := a.Parse(argv); err == nil {
			t.Fatal("accepted", argv)
		}
	}
	if _, err := a.Parse([]string{"secrets", "list"}); err == nil || !strings.Contains(err.Error(), "secrets inventory") {
		t.Fatal(err)
	}
	if _, err := a.Parse([]string{"storge", "plan"}); err == nil || !strings.Contains(err.Error(), "unknown command \"storge plan\"") {
		t.Fatal(err)
	}
}
