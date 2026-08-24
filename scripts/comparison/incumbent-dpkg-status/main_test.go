package main

import "testing"

func TestProjectionTreatsOnlyExactInstalledRecordsAsPresent(t *testing.T) {
	installed, err := parseInstalled([]byte("ca-certificates\t1\tii \nremoved\t1\trc \n"))
	if err != nil || !installed["ca-certificates"] || installed["removed"] {
		t.Fatalf("installed=%v err=%v", installed, err)
	}
	config := prescription{Manager: "dpkg", References: map[string]reference{"certificates": {Expect: "present"}, "missing": {Expect: "present"}}}
	cert := config.References["certificates"]
	cert.Authority.Name, cert.Authority.Kind = "ca-certificates", "deb"
	config.References["certificates"] = cert
	missing := config.References["missing"]
	missing.Authority.Name, missing.Authority.Kind = "not-installed", "deb"
	config.References["missing"] = missing
	result, present, err := project(config, installed)
	if err != nil || present != 1 || len(result) != 2 || result[0].State != "present" || result[1].State != "absent" {
		t.Fatalf("result=%+v present=%d err=%v", result, present, err)
	}
}
