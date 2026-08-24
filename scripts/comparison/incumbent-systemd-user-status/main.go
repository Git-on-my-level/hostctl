package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
)

type document struct {
	Manager    string               `json:"manager"`
	References map[string]reference `json:"references"`
}
type reference struct {
	Authority struct{ Name, Kind string } `json:"authority"`
	Expect    string                      `json:"expect"`
}
type observed struct {
	Name          string `json:"name"`
	AuthorityName string `json:"authority_name"`
	AuthorityKind string `json:"authority_kind"`
	Expect        string `json:"expect"`
	State         string `json:"state"`
	Activity      string `json:"activity"`
	Satisfied     bool   `json:"satisfied"`
}

func main() {
	if len(os.Args) != 2 {
		fail("usage: incumbent-systemd-user-status /absolute/path/to/services.json")
	}
	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		fail("read prescription")
	}
	var config document
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&config); err != nil {
		fail("decode prescription")
	}
	if decoder.Decode(new(any)) != io.EOF {
		fail("prescription has trailing data")
	}
	if config.Manager != "systemd_user" {
		fail("prescription is not systemd_user")
	}
	names := make([]string, 0, len(config.References))
	for name := range config.References {
		names = append(names, name)
	}
	sort.Strings(names)
	results := make([]observed, 0, len(names))
	for _, name := range names {
		item := config.References[name]
		result, err := inspect(name, item)
		if err != nil {
			fail(err.Error())
		}
		results = append(results, result)
	}
	counts := map[string]int{"total": len(results), "loaded": 0, "absent": 0, "running": 0, "waiting": 0, "failed": 0, "other": 0, "not_loaded": 0, "satisfied": 0, "unsatisfied": 0}
	for _, item := range results {
		counts[item.State]++
		counts[item.Activity]++
		if item.Satisfied {
			counts["satisfied"]++
		} else {
			counts["unsatisfied"]++
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(map[string]any{"references": results, "counts": counts}); err != nil {
		fail("encode result")
	}
}

func inspect(name string, item reference) (observed, error) {
	if !safe(item.Authority.Name) {
		return observed{}, errors.New("unsafe unit name")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "/usr/bin/systemctl", "--user", "show", item.Authority.Name, "--property=LoadState,ActiveState,SubState,Result", "--no-pager")
	command.Stdin = nil
	var stdout bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &bytes.Buffer{}
	if err := command.Run(); err != nil || stdout.Len() > 1024*1024 {
		return observed{}, fmt.Errorf("systemctl could not inspect %s", item.Authority.Name)
	}
	fields := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			return observed{}, errors.New("malformed systemctl record")
		}
		fields[parts[0]] = parts[1]
	}
	state, activity := "loaded", "other"
	if fields["LoadState"] == "not-found" {
		state, activity = "absent", "not_loaded"
	} else if fields["LoadState"] != "loaded" {
		return observed{}, errors.New("unknown load state")
	} else {
		switch fields["ActiveState"] {
		case "active":
			activity = "running"
		case "inactive":
			activity = "waiting"
		case "failed":
			activity = "failed"
		}
	}
	satisfied := state == "loaded" && ((item.Expect == "loaded" && (activity == "running" || activity == "waiting")) || (item.Expect == "running" && activity == "running"))
	return observed{Name: name, AuthorityName: item.Authority.Name, AuthorityKind: item.Authority.Kind, Expect: item.Expect, State: state, Activity: activity, Satisfied: satisfied}, nil
}
func safe(value string) bool {
	return value != "" && !strings.ContainsAny(value, "/\\\x00\r\n\t ") && !strings.HasPrefix(value, ".") && !strings.Contains(value, "..")
}
func fail(message string) { fmt.Fprintln(os.Stderr, message); os.Exit(1) }
