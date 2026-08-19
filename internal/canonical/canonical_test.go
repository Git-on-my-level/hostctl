package canonical

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// TestWriteProducesRFC8785Bytes pins the serialization rules that make a digest
// reproducible on another host: UTF-16 member ordering, minimal string escaping,
// no insignificant whitespace, and array order preserved.
func TestWriteProducesRFC8785Bytes(t *testing.T) {
	cases := map[string]struct {
		value any
		want  string
	}{
		"null":            {nil, "null"},
		"true":            {true, "true"},
		"false":           {false, "false"},
		"string":          {"plain", `"plain"`},
		"integer":         {json.Number("42"), "42"},
		"negative":        {json.Number("-1"), "-1"},
		"empty object":    {map[string]any{}, "{}"},
		"empty array":     {[]any{}, "[]"},
		"array order":     {[]any{json.Number("3"), json.Number("1")}, "[3,1]"},
		"member order":    {map[string]any{"b": json.Number("1"), "a": json.Number("2")}, `{"a":2,"b":1}`},
		"digits before a": {map[string]any{"a": json.Number("1"), "1": json.Number("2")}, `{"1":2,"a":1}`},
		// The RFC 8785 ordering case Go's byte-wise sort gets wrong: a
		// supplementary-plane character encodes as a surrogate pair starting at
		// 0xD800, which sorts BELOW U+E000, while its UTF-8 bytes sort above.
		"utf-16 surrogate order": {map[string]any{"\ue000": json.Number("1"), "\U0001F600": json.Number("2")}, "{\"\U0001F600\":2,\"\ue000\":1}"},
		// HTML escaping stays off, and U+2028/U+2029 stay literal.
		"html stays literal":      {"<a>&</a>", `"<a>&</a>"`},
		"line separator literal":  {"a\u2028b", "\"a\u2028b\""},
		"para separator literal":  {"a\u2029b", "\"a\u2029b\""},
		"control char escaped":    {"a\u0001b", `"a\u0001b"`},
		"quote and backslash":     {`a"\b`, `"a\"\\b"`},
		"tab uses short escape":   {"a\tb", `"a\tb"`},
		"nested structure":        {map[string]any{"z": []any{map[string]any{"b": nil, "a": true}}}, `{"z":[{"a":true,"b":null}]}`},
		"non-ascii stays literal": {"café", `"café"`},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			if err := Write(&out, testCase.value); err != nil {
				t.Fatal(err)
			}
			if got := out.String(); got != testCase.want {
				t.Fatalf("canonical bytes=%q want=%q", got, testCase.want)
			}
		})
	}
}

// TestWriteFailsClosedOutsideTheDomain proves the canonicalizer refuses values
// whose RFC 8785 form it does not implement, rather than emitting bytes that
// another implementation would disagree with.
func TestWriteFailsClosedOutsideTheDomain(t *testing.T) {
	cases := map[string]any{
		"fractional number": json.Number("1.5"),
		"exponent number":   json.Number("1e3"),
		"oversize integer":  json.Number("99999999999999999999"),
		"go float":          1.5,
		"go struct":         struct{ A int }{1},
		"non-string keys":   map[int]any{1: nil},
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			if err := Write(&out, value); err == nil {
				t.Fatalf("value was canonicalized as %q instead of being refused", out.String())
			}
		})
	}
}

// TestBytesRoundTripsGoValues proves Bytes honours the ordinary encoding/json
// contract (struct tags, omitempty, nesting) before canonicalizing, so a caller
// digests the same shape the schema describes.
func TestBytesRoundTripsGoValues(t *testing.T) {
	type inner struct {
		Zulu  string `json:"zulu"`
		Alpha int    `json:"alpha"`
	}
	type outer struct {
		Name    string  `json:"name"`
		Inner   inner   `json:"inner"`
		Skipped *string `json:"skipped,omitempty"`
		List    []int   `json:"list"`
	}
	got, err := Bytes(outer{Name: "n", Inner: inner{Zulu: "z", Alpha: 1}, List: []int{2, 1}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"inner":{"alpha":1,"zulu":"z"},"list":[2,1],"name":"n"}`
	if string(got) != want {
		t.Fatalf("canonical bytes=%s want=%s", got, want)
	}
}

// TestDigestIsStableAndSensitive is the property apply depends on: the same
// value always digests the same way regardless of map iteration order, and any
// change to the value moves the digest.
func TestDigestIsStableAndSensitive(t *testing.T) {
	base := map[string]any{"host": "h", "actions": []any{map[string]any{"path": "/a", "inode": "1"}}}
	first, err := Digest(base)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(first, "sha256:") || len(first) != len("sha256:")+64 {
		t.Fatalf("digest %q is not sha256:<64 hex>", first)
	}
	for i := 0; i < 64; i++ {
		again, err := Digest(map[string]any{"actions": []any{map[string]any{"inode": "1", "path": "/a"}}, "host": "h"})
		if err != nil {
			t.Fatal(err)
		}
		if again != first {
			t.Fatalf("digest is not deterministic: %s then %s", first, again)
		}
	}
	mutations := map[string]map[string]any{
		"host changed":   {"host": "i", "actions": []any{map[string]any{"path": "/a", "inode": "1"}}},
		"path changed":   {"host": "h", "actions": []any{map[string]any{"path": "/b", "inode": "1"}}},
		"inode changed":  {"host": "h", "actions": []any{map[string]any{"path": "/a", "inode": "2"}}},
		"action removed": {"host": "h", "actions": []any{}},
		"member added":   {"host": "h", "actions": []any{map[string]any{"path": "/a", "inode": "1"}}, "extra": nil},
	}
	for name, value := range mutations {
		t.Run(name, func(t *testing.T) {
			got, err := Digest(value)
			if err != nil {
				t.Fatal(err)
			}
			if got == first {
				t.Fatalf("mutating %s did not move the digest", name)
			}
		})
	}
}

// TestDigestBytesHashesContentVerbatim pins the raw-content digest used for
// files and captured command output, which must not be canonicalized.
func TestDigestBytesHashesContentVerbatim(t *testing.T) {
	// sha256 of the empty input, the standard vector.
	if got := DigestBytes(nil); got != "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatalf("empty digest=%s", got)
	}
	if DigestBytes([]byte(`{"a":1}`)) == DigestBytes([]byte(`{ "a": 1 }`)) {
		t.Fatal("DigestBytes normalized its input; it must hash bytes verbatim")
	}
}

func TestLessOrdersByUTF16CodeUnit(t *testing.T) {
	if !Less("\U0001F600", "\ue000") {
		t.Fatal("surrogate pair must sort below U+E000")
	}
	if Less("\ue000", "\U0001F600") {
		t.Fatal("ordering is not antisymmetric")
	}
	if !Less("a", "ab") || Less("ab", "a") {
		t.Fatal("a prefix must sort before its extension")
	}
	if Less("a", "a") {
		t.Fatal("equal strings must not compare less")
	}
}
