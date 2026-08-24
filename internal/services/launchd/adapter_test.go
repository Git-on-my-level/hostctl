package launchd

import "testing"

func TestParseLoadedStates(t *testing.T) {
	code := 0
	got, err := parse("example", []byte("gui/501/example = {\n\tstate = not running\n\tlast exit code = 0\n}\n"))
	if err != nil || got.State != "loaded" || got.Activity != "waiting" || got.LastExitCode == nil || *got.LastExitCode != code {
		t.Fatalf("got %#v err %v", got, err)
	}
	got, err = parse("example", []byte("gui/501/example = {\n\tstate = running\n}\n"))
	if err != nil || got.Activity != "running" {
		t.Fatalf("got %#v err %v", got, err)
	}
}

func TestParseRefusesMissingState(t *testing.T) {
	if _, err := parse("example", []byte("gui/501/example = {}")); err == nil {
		t.Fatal("expected error")
	}
}
