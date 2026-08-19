// Package canonical implements the one canonicalization and digesting rule the
// whole contract depends on: RFC 8785 JSON Canonicalization Scheme bytes and a
// sha256 digest over them.
//
// It is deliberately a separate package. The plan digest is the security
// boundary for apply: the planner produces it and apply re-derives it from the
// artifact it read off disk. If the two sides could drift, a plan could be
// rewritten between planning and mutation without moving its digest. One
// package, used by both sides, makes that drift a compile-time impossibility
// rather than a review obligation.
//
// The canonicalization domain is deliberately narrow: integral JSON numbers
// only. Plan, capability, and journal schemas use nothing else, and RFC 8785's
// ECMAScript number serialization for non-integral values is subtle enough that
// silently guessing at it would be worse than refusing. Non-integral numbers
// fail closed.
package canonical

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
)

// Bytes returns the RFC 8785 canonical JSON encoding of value.
//
// value is first marshalled with the standard encoder (HTML escaping off, so
// the bytes are the literal characters) and then re-decoded with UseNumber, so
// struct tags, omitempty, and json.Marshaler all behave exactly as they do
// anywhere else in the codebase before canonical ordering is applied.
func Bytes(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(buffer.Bytes()))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return nil, err
	}
	buffer.Reset()
	if err := Write(&buffer, decoded); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// Digest returns "sha256:<lowercase-hex>" over the canonical bytes of value.
func Digest(value any) (string, error) {
	data, err := Bytes(value)
	if err != nil {
		return "", err
	}
	return DigestBytes(data), nil
}

// DigestBytes returns "sha256:<lowercase-hex>" over data as given. It performs
// no canonicalization and exists for content that is already a byte stream
// (files, raw command output) rather than a JSON value.
func DigestBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Write serializes an already-decoded JSON value (the shapes produced by
// encoding/json with UseNumber: nil, bool, string, json.Number, []any,
// map[string]any) in RFC 8785 form. Callers holding a Go value rather than a
// decoded one want Bytes.
func Write(out *bytes.Buffer, value any) error {
	switch v := value.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		if v {
			out.WriteString("true")
		} else {
			out.WriteString("false")
		}
	case string:
		encoded, err := String(v)
		if err != nil {
			return err
		}
		out.Write(encoded)
	case json.Number:
		text := v.String()
		if strings.ContainsAny(text, ".eE") {
			return fmt.Errorf("non-integral number %q is outside the canonicalization domain", text)
		}
		if _, err := strconv.ParseInt(text, 10, 64); err != nil {
			return fmt.Errorf("invalid integral number %q: %w", text, err)
		}
		out.WriteString(text)
	case []any:
		out.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := Write(out, item); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Slice(keys, func(i, j int) bool { return Less(keys[i], keys[j]) })
		out.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				out.WriteByte(',')
			}
			encoded, err := String(key)
			if err != nil {
				return err
			}
			out.Write(encoded)
			out.WriteByte(':')
			if err := Write(out, v[key]); err != nil {
				return err
			}
		}
		out.WriteByte('}')
	default:
		return fmt.Errorf("unsupported canonical JSON value %T", value)
	}
	return nil
}

// String returns the RFC 8785 serialization of a JSON string, including its
// surrounding quotes. Go's encoder already produces the required minimal
// escaping; U+2028 and U+2029 are the two characters it escapes beyond the
// canonical set, so they are restored literally.
func String(value string) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	encoded := bytes.TrimSpace(out.Bytes())
	encoded = bytes.ReplaceAll(encoded, []byte(`\u2028`), []byte(" "))
	encoded = bytes.ReplaceAll(encoded, []byte(`\u2029`), []byte(" "))
	return encoded, nil
}

// Less reports whether left sorts before right by UTF-16 code unit, the object
// member ordering RFC 8785 requires. This is not the same as Go's byte-wise
// string comparison: a supplementary-plane character encodes to a surrogate
// pair beginning with 0xD800-0xDBFF, which sorts below U+E000-U+FFFF, while its
// UTF-8 bytes sort above.
func Less(left, right string) bool {
	a, b := utf16.Encode([]rune(left)), utf16.Encode([]rune(right))
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return len(a) < len(b)
}
