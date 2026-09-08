package supervisor

import (
	plistxml "encoding/xml"
	"fmt"
	"path"
	"strconv"
	"strings"
	"testing"

	"hostctl/internal/config"
)

func systemFixture(home string, uid int) (config.Supervisor, Paths, SystemOwner) {
	owner := SystemOwner{Name: "alice", UID: uid, GID: 20, Home: home}
	return config.Supervisor{Schedule: config.Schedule{Hour: 4, Minute: 15}}, Paths{Home: home, Binary: "/opt/hostctl/bin/hostctl", Config: "/etc/hostctl/prescription"}, owner
}

func TestSystemStorageDarwinPlistStructure(t *testing.T) {
	spec, paths, owner := systemFixture("/Users/alice", 501)
	artifacts, err := DeriveSystemStorage("darwin", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(artifacts) != 1 {
		t.Fatalf("artifacts=%d", len(artifacts))
	}
	a := artifacts[0]
	if a.Name != "dev.hostctl.storage-auto.501" {
		t.Fatalf("name=%q", a.Name)
	}
	if a.Path != "/Library/LaunchDaemons/dev.hostctl.storage-auto.501.plist" {
		t.Fatalf("path=%q", a.Path)
	}
	dict := parseLaunchdPlist(t, a.Content)
	if dict["Label"] != "dev.hostctl.storage-auto.501" {
		t.Fatalf("Label=%v", dict["Label"])
	}
	if dict["UserName"] != "alice" {
		t.Fatalf("UserName=%v", dict["UserName"])
	}
	if dict["WorkingDirectory"] != owner.Home {
		t.Fatalf("WorkingDirectory=%v", dict["WorkingDirectory"])
	}
	env := mustDict(t, dict["EnvironmentVariables"])
	if env["HOME"] != owner.Home {
		t.Fatalf("HOME=%v", env["HOME"])
	}
	if env["PATH"] != "/usr/bin:/bin:/usr/sbin:/sbin" {
		t.Fatalf("PATH=%v", env["PATH"])
	}
	args := stringList(t, dict["ProgramArguments"])
	if got, want := args, []string{paths.Binary, "--config", paths.Config, "storage", "auto"}; !equalStrings(got, want) {
		t.Fatalf("argv=%v want %v", got, want)
	}
	cal := mustDict(t, dict["StartCalendarInterval"])
	if cal["Hour"] != int64(4) || cal["Minute"] != int64(15) {
		t.Fatalf("calendar=%v", cal)
	}
	if dict["StandardOutPath"] != path.Join(owner.Home, "Library/Logs/hostctl/storage-auto.log") {
		t.Fatalf("stdout=%v", dict["StandardOutPath"])
	}
	if strings.Contains(a.Content, "LaunchAgents") {
		t.Fatal("system unit used LaunchAgents")
	}
	if !strings.Contains(a.Content, Marker) {
		t.Fatal("missing ownership marker")
	}
}

func TestSystemConfigSourceDarwinPlistStructure(t *testing.T) {
	_, paths, owner := systemFixture("/Users/alice", 501)
	artifacts, err := DeriveSystemConfigSource("darwin", paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(artifacts) != 1 {
		t.Fatalf("artifacts=%d", len(artifacts))
	}
	a := artifacts[0]
	if a.Name != "dev.hostctl.config-source-update.501" || a.Path != "/Library/LaunchDaemons/dev.hostctl.config-source-update.501.plist" {
		t.Fatalf("identity name=%q path=%q", a.Name, a.Path)
	}
	dict := parseLaunchdPlist(t, a.Content)
	if dict["Label"] != "dev.hostctl.config-source-update.501" {
		t.Fatalf("Label=%v", dict["Label"])
	}
	if dict["UserName"] != "alice" {
		t.Fatalf("UserName=%v", dict["UserName"])
	}
	env := mustDict(t, dict["EnvironmentVariables"])
	if env["HOME"] != owner.Home {
		t.Fatalf("HOME=%v", env["HOME"])
	}
	args := stringList(t, dict["ProgramArguments"])
	if got, want := args, []string{paths.Binary, "config", "source", "update"}; !equalStrings(got, want) {
		t.Fatalf("argv=%v want %v", got, want)
	}
	for _, token := range args {
		if token == "--config" {
			t.Fatal("config-source argv included --config")
		}
	}
	if dict["ExitTimeOut"] != int64(ConfigSourceTimeoutSeconds) {
		t.Fatalf("timeout=%v", dict["ExitTimeOut"])
	}
	if dict["StartInterval"] != int64(ConfigSourceIntervalMinutes*60) {
		t.Fatalf("interval=%v", dict["StartInterval"])
	}
	cal := mustDict(t, dict["StartCalendarInterval"])
	if cal["Hour"] != int64(ConfigSourceHour) || cal["Minute"] != int64(ConfigSourceMinute) {
		t.Fatalf("calendar=%v", cal)
	}
}

func TestSystemDerivationRejectsRootInvalidOwnerAndPaths(t *testing.T) {
	spec, paths, owner := systemFixture("/Users/alice", 501)
	cases := []struct {
		name  string
		owner SystemOwner
		paths Paths
	}{
		{"uid 0", SystemOwner{Name: "alice", UID: 0, GID: 20, Home: owner.Home}, paths},
		{"name root", SystemOwner{Name: "root", UID: 501, GID: 20, Home: owner.Home}, paths},
		{"negative uid", SystemOwner{Name: "alice", UID: -1, GID: 20, Home: owner.Home}, paths},
		{"negative gid", SystemOwner{Name: "alice", UID: 501, GID: -1, Home: owner.Home}, paths},
		{"empty name", SystemOwner{Name: "", UID: 501, GID: 20, Home: owner.Home}, paths},
		{"hostile name", SystemOwner{Name: "alice;rm", UID: 501, GID: 20, Home: owner.Home}, paths},
		{"numeric name", SystemOwner{Name: "501", UID: 501, GID: 20, Home: owner.Home}, paths},
		{"injection name", SystemOwner{Name: "alice$(id)", UID: 501, GID: 20, Home: owner.Home}, paths},
		{"uppercase name", SystemOwner{Name: "Alice", UID: 501, GID: 20, Home: owner.Home}, paths},
		{"relative home", SystemOwner{Name: "alice", UID: 501, GID: 20, Home: "Users/alice"}, Paths{Home: "Users/alice", Binary: paths.Binary, Config: paths.Config}},
		{"unclean home", SystemOwner{Name: "alice", UID: 501, GID: 20, Home: "/Users/alice/"}, Paths{Home: "/Users/alice/", Binary: paths.Binary, Config: paths.Config}},
		{"dotdot home", SystemOwner{Name: "alice", UID: 501, GID: 20, Home: "/Users/alice/../alice"}, Paths{Home: "/Users/alice/../alice", Binary: paths.Binary, Config: paths.Config}},
		{"home root", SystemOwner{Name: "alice", UID: 501, GID: 20, Home: "/"}, Paths{Home: "/", Binary: paths.Binary, Config: paths.Config}},
		{"home mismatch", owner, Paths{Home: "/Users/bob", Binary: paths.Binary, Config: paths.Config}},
		{"missing binary", owner, Paths{Home: owner.Home, Config: paths.Config}},
		{"missing config", owner, Paths{Home: owner.Home, Binary: paths.Binary}},
		{"relative binary", owner, Paths{Home: owner.Home, Binary: "opt/hostctl", Config: paths.Config}},
		{"newline home", SystemOwner{Name: "alice", UID: 501, GID: 20, Home: "/Users/alice\n/tmp"}, Paths{Home: "/Users/alice\n/tmp", Binary: paths.Binary, Config: paths.Config}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DeriveSystemStorage("darwin", spec, tc.paths, tc.owner); err == nil {
				t.Fatal("storage accepted")
			}
			if _, err := DeriveSystemStorage("linux", spec, tc.paths, tc.owner); err == nil {
				t.Fatal("linux storage accepted")
			}
			if tc.name == "missing config" {
				if _, err := DeriveSystemConfigSource("darwin", tc.paths, tc.owner); err != nil {
					t.Fatalf("config-source requires config: %v", err)
				}
				if _, err := DeriveSystemConfigSource("linux", tc.paths, tc.owner); err != nil {
					t.Fatalf("linux config-source requires config: %v", err)
				}
				return
			}
			if _, err := DeriveSystemConfigSource("darwin", tc.paths, tc.owner); err == nil {
				t.Fatal("config-source accepted")
			}
		})
	}
}

func TestSystemDerivationHostileCharactersEscapedOrRefused(t *testing.T) {
	spec, _, owner := systemFixture("/Users/alice", 501)
	hostile := Paths{Home: owner.Home, Binary: "/opt/hostctl/bin/hostctl&rm<x>", Config: `/etc/hostctl/"prescription"`}
	artifacts, err := DeriveSystemStorage("darwin", spec, hostile, owner)
	if err != nil {
		t.Fatal(err)
	}
	content := artifacts[0].Content
	if strings.Contains(content, "hostctl&rm") || strings.Contains(content, "<x>") {
		t.Fatalf("unescaped XML:\n%s", content)
	}
	if !strings.Contains(content, "hostctl&amp;rm&lt;x&gt;") || !strings.Contains(content, "&quot;prescription&quot;") {
		t.Fatalf("missing XML escapes:\n%s", content)
	}
	dict := parseLaunchdPlist(t, content)
	args := stringList(t, dict["ProgramArguments"])
	if args[0] != hostile.Binary || args[2] != hostile.Config {
		t.Fatalf("parsed argv lost original paths: %v", args)
	}

	linuxPaths := Paths{Home: "/home/alice", Binary: `/opt/hostctl/bin/hostctl"evil`, Config: "/etc/hostctl/prescription"}
	linuxOwner := SystemOwner{Name: "alice", UID: 501, GID: 20, Home: "/home/alice"}
	linux, err := DeriveSystemStorage("linux", spec, linuxPaths, linuxOwner)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(linux[0].Content, `\"evil`) {
		t.Fatalf("linux quote not escaped:\n%s", linux[0].Content)
	}
	if strings.Contains(linux[0].Content, `ExecStart="/opt/hostctl/bin/hostctl"evil`) {
		t.Fatal("linux interpolated raw quote")
	}

	percent := Paths{Home: "/home/alice", Binary: "/opt/hostctl/%n", Config: "/etc/hostctl/prescription"}
	if _, err := DeriveSystemStorage("linux", spec, percent, linuxOwner); err == nil {
		t.Fatal("linux accepted systemd specifier")
	}
	if _, err := DeriveSystemStorage("darwin", spec, Paths{Home: owner.Home, Binary: "/opt/hostctl/%n", Config: "/etc/hostctl/prescription"}, owner); err != nil {
		t.Fatalf("darwin should XML-escape percent: %v", err)
	}

	if _, err := DeriveSystemStorage("darwin", spec, pathsWithHome(owner, owner.Home), SystemOwner{Name: `alice"`, UID: 501, GID: 20, Home: owner.Home}); err == nil {
		t.Fatal("quoted account name accepted")
	}
}

func TestSystemDerivationUIDIdentitySeparation(t *testing.T) {
	spec, paths501, owner501 := systemFixture("/Users/alice", 501)
	owner502 := SystemOwner{Name: "bob", UID: 502, GID: 20, Home: "/Users/bob"}
	paths502 := Paths{Home: owner502.Home, Binary: paths501.Binary, Config: paths501.Config}
	for _, goos := range []string{"darwin", "linux"} {
		one, err := DeriveSystemStorage(goos, spec, paths501, owner501)
		if err != nil {
			t.Fatal(err)
		}
		two, err := DeriveSystemStorage(goos, spec, paths502, owner502)
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]bool{}
		paths := map[string]bool{}
		for _, a := range append(append([]Artifact{}, one...), two...) {
			if names[a.Name] || paths[a.Path] {
				t.Fatalf("%s colliding identity %q %q", goos, a.Name, a.Path)
			}
			names[a.Name] = true
			paths[a.Path] = true
			if !strings.Contains(a.Name, strconv.Itoa(501)) && !strings.Contains(a.Name, strconv.Itoa(502)) {
				t.Fatalf("%s name omitted uid: %q", goos, a.Name)
			}
		}
	}
}

func TestSystemDerivationNeverRootExecution(t *testing.T) {
	spec, paths, owner := systemFixture("/Users/alice", 501)
	for _, goos := range []string{"darwin", "linux"} {
		storage, err := DeriveSystemStorage(goos, spec, pathsForGOOS(goos, owner, paths), ownerForGOOS(goos, owner))
		if err != nil {
			t.Fatal(err)
		}
		source, err := DeriveSystemConfigSource(goos, pathsForGOOS(goos, owner, paths), ownerForGOOS(goos, owner))
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range append(storage, source...) {
			if strings.Contains(a.Content, "<key>UserName</key><string>root</string>") || strings.Contains(a.Content, "User=root") || strings.Contains(a.Content, "User=0\n") {
				t.Fatalf("%s %s executes as root:\n%s", goos, a.Name, a.Content)
			}
		}
		if goos == "darwin" {
			if parseLaunchdPlist(t, storage[0].Content)["UserName"] != "alice" {
				t.Fatal("darwin storage omitted non-root UserName")
			}
			if parseLaunchdPlist(t, source[0].Content)["UserName"] != "alice" {
				t.Fatal("darwin config-source omitted non-root UserName")
			}
		}
	}
}

func TestSystemLinuxServiceTimerIdentities(t *testing.T) {
	spec, _, _ := systemFixture("/home/alice", 501)
	owner := SystemOwner{Name: "alice", UID: 501, GID: 20, Home: "/home/alice"}
	paths := Paths{Home: owner.Home, Binary: "/opt/hostctl/bin/hostctl", Config: "/etc/hostctl/prescription"}
	storage, err := DeriveSystemStorage("linux", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(storage) != 2 {
		t.Fatalf("storage artifacts=%d", len(storage))
	}
	if storage[0].Name != "hostctl-storage-auto-501.service" || storage[0].Path != "/etc/systemd/system/hostctl-storage-auto-501.service" {
		t.Fatalf("storage service %+v", storage[0])
	}
	if storage[1].Name != "hostctl-storage-auto-501.timer" || storage[1].Path != "/etc/systemd/system/hostctl-storage-auto-501.timer" {
		t.Fatalf("storage timer %+v", storage[1])
	}
	if systemdField(storage[0].Content, "User") != "alice" || systemdField(storage[0].Content, "Group") != "20" {
		t.Fatalf("storage user/group %q %q", systemdField(storage[0].Content, "User"), systemdField(storage[0].Content, "Group"))
	}
	if systemdField(storage[0].Content, "Environment") != `"HOME=/home/alice"` {
		t.Fatalf("storage HOME %q", systemdField(storage[0].Content, "Environment"))
	}
	if systemdField(storage[1].Content, "Unit") != "hostctl-storage-auto-501.service" {
		t.Fatalf("timer unit %q", systemdField(storage[1].Content, "Unit"))
	}
	if !strings.Contains(storage[1].Content, "OnCalendar=*-*-* 04:15:00") {
		t.Fatalf("calendar missing:\n%s", storage[1].Content)
	}

	source, err := DeriveSystemConfigSource("linux", paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	if source[0].Name != "hostctl-config-source-update-501.service" || source[1].Name != "hostctl-config-source-update-501.timer" {
		t.Fatalf("source identity %q %q", source[0].Name, source[1].Name)
	}
	if source[0].Path != "/etc/systemd/system/hostctl-config-source-update-501.service" {
		t.Fatalf("source path %q", source[0].Path)
	}
	if systemdField(source[1].Content, "Unit") != "hostctl-config-source-update-501.service" {
		t.Fatalf("source timer unit %q", systemdField(source[1].Content, "Unit"))
	}
	if !strings.Contains(source[1].Content, "OnCalendar=*-*-* 03:30:00") || !strings.Contains(source[1].Content, "OnUnitActiveSec=3600s") {
		t.Fatalf("source schedule:\n%s", source[1].Content)
	}
	if systemdField(source[0].Content, "TimeoutStartSec") != strconv.Itoa(ConfigSourceTimeoutSeconds) {
		t.Fatalf("timeout %q", systemdField(source[0].Content, "TimeoutStartSec"))
	}
	if !strings.Contains(source[0].Content, `ExecStart="/opt/hostctl/bin/hostctl" config source update`) {
		t.Fatalf("source argv:\n%s", source[0].Content)
	}
	if strings.Contains(source[0].Content, "--config") || strings.Contains(source[0].Content, "storage auto") {
		t.Fatalf("source reused storage argv:\n%s", source[0].Content)
	}
}

func TestSystemConfigSourceIdentityDistinctFromStorage(t *testing.T) {
	spec, paths, owner := systemFixture("/Users/alice", 501)
	for _, goos := range []string{"darwin", "linux"} {
		p := pathsForGOOS(goos, owner, paths)
		o := ownerForGOOS(goos, owner)
		storage, err := DeriveSystemStorage(goos, spec, p, o)
		if err != nil {
			t.Fatal(err)
		}
		source, err := DeriveSystemConfigSource(goos, p, o)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, a := range append(append([]Artifact{}, storage...), source...) {
			if seen[a.Name] || seen[a.Path] {
				t.Fatalf("%s identity collision %q %q", goos, a.Name, a.Path)
			}
			seen[a.Name] = true
			seen[a.Path] = true
		}
	}
}

func TestSystemScheduleAndPriorityRetained(t *testing.T) {
	minutes := 60
	normal := "normal"
	spec := config.Supervisor{Schedule: config.Schedule{Hour: 4, Minute: 15, IntervalMinutes: &minutes}, ResourcePriority: &normal}
	_, paths, owner := systemFixture("/Users/alice", 501)
	darwin, err := DeriveSystemStorage("darwin", spec, paths, owner)
	if err != nil {
		t.Fatal(err)
	}
	dict := parseLaunchdPlist(t, darwin[0].Content)
	if dict["StartInterval"] != int64(3600) {
		t.Fatalf("StartInterval=%v", dict["StartInterval"])
	}
	if dict["ProcessType"] != "Standard" || dict["LowPriorityIO"] != false {
		t.Fatalf("priority=%v %v", dict["ProcessType"], dict["LowPriorityIO"])
	}
	cal := mustDict(t, dict["StartCalendarInterval"])
	if cal["Hour"] != int64(4) {
		t.Fatalf("calendar lost: %v", cal)
	}

	linuxOwner := SystemOwner{Name: "alice", UID: 501, GID: 20, Home: "/home/alice"}
	linuxPaths := Paths{Home: linuxOwner.Home, Binary: paths.Binary, Config: paths.Config}
	linux, err := DeriveSystemStorage("linux", spec, linuxPaths, linuxOwner)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(linux[0].Content, "Nice=0\nIOSchedulingClass=best-effort\nIOSchedulingPriority=4\n") {
		t.Fatalf("linux priority:\n%s", linux[0].Content)
	}
	if !strings.Contains(linux[1].Content, "OnUnitActiveSec=3600s") || !strings.Contains(linux[1].Content, "OnCalendar=*-*-* 04:15:00") {
		t.Fatalf("linux schedule:\n%s", linux[1].Content)
	}
}

func TestSystemUnsupportedGOOS(t *testing.T) {
	spec, paths, owner := systemFixture("/Users/alice", 501)
	if _, err := DeriveSystemStorage("windows", spec, paths, owner); err == nil {
		t.Fatal("windows storage accepted")
	}
	if _, err := DeriveSystemConfigSource("plan9", paths, owner); err == nil {
		t.Fatal("plan9 config-source accepted")
	}
}

func pathsWithHome(owner SystemOwner, home string) Paths {
	return Paths{Home: home, Binary: "/opt/hostctl/bin/hostctl", Config: "/etc/hostctl/prescription"}
}

func ownerForGOOS(goos string, owner SystemOwner) SystemOwner {
	if goos == "linux" {
		owner.Home = "/home/alice"
	}
	return owner
}

func pathsForGOOS(goos string, owner SystemOwner, paths Paths) Paths {
	o := ownerForGOOS(goos, owner)
	paths.Home = o.Home
	return paths
}

func systemdField(content, key string) string {
	prefix := key + "="
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimPrefix(line, prefix)
		}
	}
	return ""
}

func parseLaunchdPlist(t *testing.T, content string) map[string]any {
	t.Helper()
	const doctype = `<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">`
	if !strings.Contains(content, doctype) || !strings.Contains(content, "<plist version=\"1.0\">") {
		t.Fatalf("plist wrapper missing:\n%s", content)
	}
	stripped := strings.Replace(content, doctype, "", 1)
	for {
		start := strings.Index(stripped, "<!--")
		if start < 0 {
			break
		}
		end := strings.Index(stripped[start:], "-->")
		if end < 0 {
			t.Fatalf("unterminated plist comment:\n%s", content)
		}
		stripped = stripped[:start] + stripped[start+end+3:]
	}
	dict, err := parsePlistDict([]byte(stripped))
	if err != nil {
		t.Fatalf("parse plist: %v\n%s", err, content)
	}
	return dict
}

type plistNode struct {
	XMLName plistxml.Name
	Text    string      `xml:",chardata"`
	Nodes   []plistNode `xml:",any"`
}

func parsePlistDict(data []byte) (map[string]any, error) {
	var root plistNode
	if err := plistxml.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	if root.XMLName.Local != "plist" || len(root.Nodes) != 1 {
		return nil, fmt.Errorf("expected one plist root value")
	}
	value, err := plistValue(root.Nodes[0])
	if err != nil {
		return nil, err
	}
	m, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("plist root is not a dictionary")
	}
	return m, nil
}

func plistValue(node plistNode) (any, error) {
	switch node.XMLName.Local {
	case "dict":
		if len(node.Nodes)%2 != 0 {
			return nil, fmt.Errorf("plist dictionary has unmatched key")
		}
		m := map[string]any{}
		for i := 0; i < len(node.Nodes); i += 2 {
			if node.Nodes[i].XMLName.Local != "key" {
				return nil, fmt.Errorf("plist dictionary entry is not a key")
			}
			key := strings.TrimSpace(node.Nodes[i].Text)
			value, err := plistValue(node.Nodes[i+1])
			if err != nil {
				return nil, err
			}
			m[key] = value
		}
		return m, nil
	case "array":
		out := make([]any, 0, len(node.Nodes))
		for _, child := range node.Nodes {
			value, err := plistValue(child)
			if err != nil {
				return nil, err
			}
			out = append(out, value)
		}
		return out, nil
	case "string":
		return strings.TrimSpace(node.Text), nil
	case "integer":
		value, err := strconv.ParseInt(strings.TrimSpace(node.Text), 10, 64)
		if err != nil {
			return nil, err
		}
		return value, nil
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return nil, fmt.Errorf("unsupported plist element %q", node.XMLName.Local)
	}
}

func mustDict(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("not dict: %T", v)
	}
	return m
}

func stringList(t *testing.T, v any) []string {
	t.Helper()
	arr, ok := v.([]any)
	if !ok {
		t.Fatalf("not array: %T", v)
	}
	out := make([]string, len(arr))
	for i, item := range arr {
		s, ok := item.(string)
		if !ok {
			t.Fatalf("item %d not string: %T", i, item)
		}
		out[i] = s
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestSystemDerivationRejectsEnvironmentExpansionAndInvalidUTF8(t *testing.T) {
	spec, paths, owner := systemFixture("/home/alice", 501)
	paths.Binary = "/opt/$RUNTIME/hostctl"
	if _, err := DeriveSystemStorage("linux", spec, paths, owner); err == nil {
		t.Fatal("systemd environment expansion accepted in binary path")
	}
	if _, err := DeriveSystemConfigSource("linux", paths, owner); err == nil {
		t.Fatal("systemd environment expansion accepted in config-source binary path")
	}
	paths.Binary = "/opt/" + string([]byte{0xff}) + "/hostctl"
	for _, goos := range []string{"linux", "darwin"} {
		if _, err := DeriveSystemStorage(goos, spec, paths, owner); err == nil {
			t.Fatalf("invalid UTF-8 accepted for %s", goos)
		}
	}
}

func TestSystemEnvironmentQuotesWholeHomeAssignment(t *testing.T) {
	spec, paths, owner := systemFixture("/home/owner home", 501)
	for _, derive := range []func() ([]Artifact, error){
		func() ([]Artifact, error) { return DeriveSystemStorage("linux", spec, paths, owner) },
		func() ([]Artifact, error) { return DeriveSystemConfigSource("linux", paths, owner) },
	} {
		artifacts, err := derive()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(artifacts[0].Content, "Environment=\"HOME=/home/owner home\"\n") {
			t.Fatal("HOME assignment not quoted as one value")
		}
	}
}
