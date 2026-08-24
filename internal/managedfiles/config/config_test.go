package config

import (
	"strings"
	"testing"
)

const validDocument = `{"schema_version":"1.0","host_id":"linux:LIVE","reviewed_at":"2026-08-24T00:00:00Z","valid_until":"2027-08-24T00:00:00Z","authorities":{"docs":{"kind":"directory","root":"/srv/docs"}},"references":{"shell":{"source":{"authority":"docs","path":"shell/rc","kind":"regular_file","sha256":"sha256:0000000000000000000000000000000000000000000000000000000000000000","max_bytes":1024},"target":{"path":"/home/example/.rc","kind":"symlink","link_style":"absolute"},"expect":"current","description":"Shell config"}},"coverage":{"min_current":1}}`

func TestDecodeStrictManagedFilesConfig(t *testing.T) {
	config, err := Decode([]byte(validDocument))
	if err != nil || config.References["shell"].Name != "shell" || ExpectedSourcePath(config, config.References["shell"]) != "/srv/docs/shell/rc" {
		t.Fatalf("config=%+v err=%v", config, err)
	}
	for name, document := range map[string]string{
		"unknown":         strings.Replace(validDocument, `"coverage"`, `"unknown":true,"coverage"`, 1),
		"escape":          strings.Replace(validDocument, `"shell/rc"`, `"../rc"`, 1),
		"relative-root":   strings.Replace(validDocument, `"/srv/docs"`, `"srv/docs"`, 1),
		"relative-target": strings.Replace(validDocument, `"/home/example/.rc"`, `"home/example/.rc"`, 1),
		"uppercase-hash":  strings.Replace(validDocument, strings.Repeat("0", 64), strings.Repeat("A", 64), 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Decode([]byte(document)); err == nil {
				t.Fatal("invalid document succeeded")
			}
		})
	}
}
