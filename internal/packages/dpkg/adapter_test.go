package dpkg

import (
	"reflect"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/packages"
)

func TestParseStatusIncludesOnlyFullyInstalledRecords(t *testing.T) {
	output := []byte("git\t1:2.43.0-1ubuntu7.3\tii \nold\t1.0\trc \nlibc6:arm64\t2.39\tii \n")
	observed, err := parseStatus(output)
	if err != nil {
		t.Fatal(err)
	}
	if len(observed) != 2 {
		t.Fatalf("observed=%v", observed)
	}
	git := observed[packages.Identity{Kind: "deb", Name: "git"}]
	if !reflect.DeepEqual(git.Versions, []string{"1:2.43.0-1ubuntu7.3"}) {
		t.Fatalf("git versions=%v", git.Versions)
	}
	if _, exists := observed[packages.Identity{Kind: "deb", Name: "old"}]; exists {
		t.Fatal("residual config record counted as installed")
	}
}

func TestParseStatusRejectsMalformedAndDuplicateRecords(t *testing.T) {
	for _, output := range [][]byte{
		[]byte("git\t1.0\n"),
		[]byte("git\t1.0\tii \ngit\t2.0\tii \n"),
		[]byte("git\t1.0\tii \x00\n"),
	} {
		if _, err := parseStatus(output); err == nil {
			t.Fatalf("accepted malformed output %q", output)
		}
	}
}
