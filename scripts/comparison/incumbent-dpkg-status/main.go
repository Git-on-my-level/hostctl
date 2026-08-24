package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
)

type prescription struct {
	SchemaVersion string               `json:"schema_version"`
	HostID        string               `json:"host_id"`
	ReviewedAt    string               `json:"reviewed_at"`
	ValidUntil    string               `json:"valid_until"`
	Manager       string               `json:"manager"`
	References    map[string]reference `json:"references"`
	Coverage      struct {
		MinPresent int `json:"min_present"`
	} `json:"coverage"`
}

type reference struct {
	Authority struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	} `json:"authority"`
	Expect      string `json:"expect"`
	Description string `json:"description"`
}

type projected struct {
	Name          string `json:"name"`
	AuthorityKind string `json:"authority_kind"`
	State         string `json:"state"`
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: incumbent-dpkg-status /absolute/path/to/packages.json")
		os.Exit(2)
	}
	document, err := os.ReadFile(os.Args[1])
	if err != nil {
		fail(err)
	}
	config, err := decodePrescription(document)
	if err != nil {
		fail(err)
	}
	command := exec.Command("/usr/bin/dpkg-query", "-W", "-f=${binary:Package}\\t${Version}\\t${db:Status-Abbrev}\\n")
	command.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL=C"}
	output, err := command.Output()
	if err != nil {
		fail(fmt.Errorf("dpkg-query failed"))
	}
	installed, err := parseInstalled(output)
	if err != nil {
		fail(err)
	}
	result, present, err := project(config, installed)
	if err != nil {
		fail(err)
	}
	envelope := map[string]any{"references": result, "counts": map[string]int{"total": len(result), "present": present, "absent": len(result) - present}}
	if err := json.NewEncoder(os.Stdout).Encode(envelope); err != nil {
		fail(err)
	}
}

func decodePrescription(data []byte) (prescription, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var config prescription
	if err := decoder.Decode(&config); err != nil {
		return prescription{}, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return prescription{}, fmt.Errorf("multiple JSON documents")
	}
	if config.Manager != "dpkg" || len(config.References) == 0 {
		return prescription{}, fmt.Errorf("prescription is not a non-empty dpkg declaration")
	}
	return config, nil
}

func parseInstalled(output []byte) (map[string]bool, error) {
	if bytes.IndexByte(output, 0) >= 0 {
		return nil, fmt.Errorf("dpkg output contains NUL")
	}
	installed := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSuffix(string(output), "\n"), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 3 || fields[0] == "" || fields[1] == "" || len(fields[2]) != 3 {
			return nil, fmt.Errorf("dpkg output contains a malformed record")
		}
		if fields[2] == "ii " {
			if installed[fields[0]] {
				return nil, fmt.Errorf("dpkg output contains a duplicate installed identity")
			}
			installed[fields[0]] = true
		}
	}
	return installed, nil
}

func project(config prescription, installed map[string]bool) ([]projected, int, error) {
	names := make([]string, 0, len(config.References))
	for name := range config.References {
		names = append(names, name)
	}
	sort.Strings(names)
	result := make([]projected, 0, len(names))
	present := 0
	for _, name := range names {
		reference := config.References[name]
		if reference.Authority.Kind != "deb" || reference.Authority.Name == "" || reference.Expect != "present" {
			return nil, 0, fmt.Errorf("reference %q is outside the dpkg presence comparison contract", name)
		}
		state := "absent"
		if installed[reference.Authority.Name] {
			state = "present"
			present++
		}
		result = append(result, projected{Name: name, AuthorityKind: "deb", State: state})
	}
	return result, present, nil
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(2)
}
