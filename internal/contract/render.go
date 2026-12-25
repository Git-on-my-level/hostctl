package contract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrorLineLimit bounds the one JSON line a failing command writes to stderr.
const ErrorLineLimit = 300

// wire is the default stdout shape: Envelope without its empty members.
type wire struct {
	SchemaVersion   string         `json:"schema_version"`
	Command         string         `json:"command"`
	RequestID       string         `json:"request_id,omitempty"`
	GeneratedAt     string         `json:"generated_at,omitempty"`
	Host            map[string]any `json:"host,omitempty"`
	Config          map[string]any `json:"config,omitempty"`
	SideEffectClass string         `json:"side_effect_class,omitempty"`
	OK              bool           `json:"ok"`
	Result          any            `json:"result,omitempty"`
	Warnings        []wireMessage  `json:"warnings,omitempty"`
	Errors          []wireMessage  `json:"errors,omitempty"`
	NextActions     []wireMessage  `json:"next_actions,omitempty"`
	Limits          *wireLimits    `json:"limits,omitempty"`
}

type wireMessage struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

type wireLimits struct {
	Limited bool    `json:"limited"`
	Reason  *string `json:"reason,omitempty"`
}

// selfDescribing commands answer from the binary alone. They inspect neither
// host nor config, so their output has nothing to say about either.
func selfDescribing(command string) bool {
	switch command {
	case "version", "help", "schema", "explain":
		return true
	}
	return false
}

// summary commands are the frequent reads whose provenance `context` or
// `<command> --verbose` can supply on demand.
func summary(command string) bool {
	switch command {
	case "storage.status", "secrets.status", "packages.status", "managed-files.status", "services.status":
		return true
	}
	return false
}

// observation reports whether null result members may be dropped. Frozen plans,
// review sheets and the records of commands that can write are excluded: a
// caller saves those and hands them back, or keeps them as evidence.
func observation(command string) bool {
	switch command {
	case "context", "doctor", "install.check", "config.lint", "config.source.status", "storage.census", "storage.preview", "secrets.resolve":
		return true
	}
	return selfDescribing(command) || strings.HasPrefix(command, "capabilities.") ||
		strings.HasSuffix(command, ".status") || strings.HasSuffix(command, ".inventory") || strings.HasSuffix(command, ".doctor")
}

func compact(e Envelope) (wire, error) {
	out := wire{SchemaVersion: e.SchemaVersion, Command: e.Command, OK: e.OK, Result: e.Result,
		Warnings: compactMessages(e.Warnings), Errors: compactMessages(e.Errors), NextActions: compactMessages(e.NextActions)}
	if observation(e.Command) && e.Result != nil {
		pruned, err := withoutNulls(e.Result)
		if err != nil {
			return wire{}, err
		}
		out.Result = pruned
	}
	if selfDescribing(e.Command) {
		return out, nil
	}
	out.GeneratedAt, out.SideEffectClass = e.GeneratedAt, e.SideEffectClass
	out.Limits = &wireLimits{Limited: e.Limits.Limited, Reason: e.Limits.Reason}
	if summary(e.Command) && e.OK && e.Config.State == "ready" {
		out.Config = map[string]any{"state": e.Config.State}
		return out, nil
	}
	out.RequestID = e.RequestID
	host, err := withoutNulls(e.Host)
	if err != nil {
		return wire{}, err
	}
	config, err := withoutNulls(e.Config)
	if err != nil {
		return wire{}, err
	}
	out.Host, _ = host.(map[string]any)
	out.Config, _ = config.(map[string]any)
	if len(e.Config.Diagnostics) == 0 {
		delete(out.Config, "diagnostics")
	}
	return out, nil
}

func compactMessages(messages []Message) []wireMessage {
	out := make([]wireMessage, 0, len(messages))
	for _, message := range messages {
		out = append(out, wireMessage(message))
	}
	return out
}

// MarshalCompact encodes the default stdout form: one line, empty envelope
// members omitted, and null members omitted from observation results. Empty
// arrays inside a result stay, because "looked and found none" is an answer.
func MarshalCompact(e Envelope) ([]byte, error) {
	out, err := compact(e)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

// withoutNulls round-trips value through JSON and drops null object members.
// Array elements keep their positions.
func withoutNulls(value any) (any, error) {
	decoded, err := generic(value)
	if err != nil {
		return nil, err
	}
	return dropNulls(decoded), nil
}

func generic(value any) (any, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var decoded any
	err = decoder.Decode(&decoded)
	return decoded, err
}

func dropNulls(value any) any {
	switch v := value.(type) {
	case map[string]any:
		for key, member := range v {
			if member == nil {
				delete(v, key)
				continue
			}
			v[key] = dropNulls(member)
		}
	case []any:
		for i := range v {
			v[i] = dropNulls(v[i])
		}
	}
	return value
}

// ------------------------------------------------------------- stderr errors

// ErrorLine is the one line every nonzero exit writes to stderr. WriteSent is
// false only when nothing can have been written.
type ErrorLine struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
	WriteSent bool   `json:"write_sent"`
	Next      string `json:"next"`
}

// Marshal encodes the line within ErrorLineLimit bytes, newline excluded. Next
// must stay runnable, so an oversized one is replaced rather than cut; Message
// is cut, visibly.
func (l ErrorLine) Marshal() []byte {
	encode := func() []byte {
		var out bytes.Buffer
		encoder := json.NewEncoder(&out)
		encoder.SetEscapeHTML(false)
		_ = encoder.Encode(l) // strings and booleans always encode
		return bytes.TrimSuffix(out.Bytes(), []byte("\n"))
	}
	l.Message = strings.ToValidUTF8(l.Message, "?")
	if len(l.Next) > ErrorLineLimit/3 {
		l.Next = "hostctl explain --code " + l.Code
	}
	data := encode()
	message := []rune(l.Message)
	for len(data) > ErrorLineLimit && len(message) > 0 {
		cut := (len(data) - ErrorLineLimit + utf8.UTFMax) / utf8.UTFMax
		message = message[:max(0, len(message)-cut)]
		l.Message = string(message) + "…"
		data = encode()
	}
	return data
}

// transient codes describe contention, a deadline or a race, so the same
// command can succeed later with nothing changed. A lock failure is decided by
// its cause instead: a held lock clears, a missing one does not.
var transient = map[string]bool{
	"claims_publish_busy": true, "config_changed_during_probe": true, "config_source_update_timeout": true,
	"growth_probe_failed": true, "storage_lock_wait_interrupted": true,
}

// ErrorLineFor reduces a failed envelope to its stderr line.
func ErrorLineFor(e Envelope, exit int) ErrorLine {
	line := ErrorLine{Code: "output_encode_failed", Message: "command failed without an error record", Next: "hostctl context"}
	if len(e.Errors) > 0 {
		first := e.Errors[0]
		cause, _ := first.Details["error"].(string)
		line = ErrorLine{Code: first.Code, Message: first.Message + detailText(first.Details), Next: "hostctl explain --code " + first.Code}
		line.Retryable = transient[first.Code] || (strings.HasSuffix(first.Code, "_lock_unavailable") && strings.Contains(cause, "held by another process"))
	}
	if len(e.NextActions) > 0 {
		// An argv with a <placeholder> is guidance, not a runnable command.
		if argv, ok := e.NextActions[0].Details["argv"].([]string); ok && len(argv) > 0 && !strings.Contains(strings.Join(argv, " "), "<") {
			line.Next = shellWords(argv)
		}
	}
	if exit == ExitUsage {
		line.Next = "hostctl " + strings.ReplaceAll(e.Command, ".", " ") + " --help"
	}
	line.WriteSent = mayHaveWritten(e, exit)
	line.Retryable = line.Retryable && !line.WriteSent
	return line
}

// mayHaveWritten answers no only when that is certain: a read-only command, or
// a refusal that ended before the write. A config change can be noticed after a
// write as well as before one.
func mayHaveWritten(e Envelope, exit int) bool {
	if e.SideEffectClass == "read_only" {
		return false
	}
	refused := exit == ExitUsage || exit == ExitRefusal || exit == ExitConfig
	return !refused || (len(e.Errors) > 0 && e.Errors[0].Code == "config_changed_during_probe")
}

// detailText appends the scalar details, which name the thing that failed.
func detailText(details map[string]any) string {
	var parts []string
	for _, key := range sortedKeys(details) {
		switch value := details[key].(type) {
		case string:
			parts = append(parts, key+"="+value)
		case bool, int, int64:
			parts = append(parts, fmt.Sprintf("%s=%v", key, value))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

func shellWords(argv []string) string {
	words := make([]string, len(argv))
	for i, word := range argv {
		if word == "" || strings.ContainsAny(word, " \t\n\"'\\$`&|;()*?[]{}~#!") {
			word = "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
		}
		words[i] = word
	}
	return strings.Join(words, " ")
}

// ------------------------------------------------------------ text rendering

// MarshalText renders a short summary for a person: a verdict line, one line
// per scalar or group of scalars, and one line per row.
func MarshalText(e Envelope) ([]byte, error) {
	view, err := compact(e)
	if err != nil {
		return nil, err
	}
	result, err := withoutNulls(view.Result)
	if err != nil {
		return nil, err
	}
	var out strings.Builder
	verdict := "ok"
	if !e.OK {
		verdict = "failed"
	}
	fmt.Fprintf(&out, "%s: %s\n", strings.ReplaceAll(e.Command, ".", " "), verdict)
	if !selfDescribing(e.Command) && e.Config.State != "ready" {
		fmt.Fprintf(&out, "config: %s\n", e.Config.State)
	}
	if fields, ok := result.(map[string]any); ok {
		writeText(&out, "", fields)
	}
	for _, group := range []struct {
		label    string
		messages []Message
	}{{"error", e.Errors}, {"warning", e.Warnings}} {
		for _, message := range group.messages {
			fmt.Fprintf(&out, "%s: %s: %s\n", group.label, message.Code, plain(message.Message+detailText(message.Details)))
		}
	}
	if e.Limits.Limited {
		reason := "unstated"
		if e.Limits.Reason != nil {
			reason = *e.Limits.Reason
		}
		fmt.Fprintf(&out, "limited: %s\n", plain(reason))
	}
	for _, action := range e.NextActions {
		if argv, ok := action.Details["argv"].([]string); ok {
			fmt.Fprintf(&out, "next: %s\n", plain(shellWords(argv)))
		}
	}
	return []byte(out.String()), nil
}

func writeText(out *strings.Builder, prefix string, fields map[string]any) {
	for _, key := range sortedKeys(fields) {
		name := prefix + key
		switch value := fields[key].(type) {
		case map[string]any:
			if flat(value) {
				if len(value) > 0 {
					fmt.Fprintf(out, "%s: %s\n", name, inline(value))
				}
				continue
			}
			writeText(out, name+".", value)
		case []any:
			if len(value) == 0 {
				continue
			}
			if _, rows := value[0].(map[string]any); !rows {
				fmt.Fprintf(out, "%s: %s\n", name, inline(value))
				continue
			}
			fmt.Fprintf(out, "%s: %d\n", name, len(value))
			for _, row := range value {
				fmt.Fprintf(out, "  %s\n", inline(row))
			}
		default:
			fmt.Fprintf(out, "%s: %s\n", name, inline(value))
		}
	}
}

func flat(fields map[string]any) bool {
	for _, value := range fields {
		switch value.(type) {
		case map[string]any, []any:
			return false
		}
	}
	return true
}

func inline(value any) string {
	switch v := value.(type) {
	case map[string]any:
		var parts []string
		for _, key := range sortedKeys(v) {
			switch nested := v[key].(type) {
			case map[string]any:
				if len(nested) > 0 {
					parts = append(parts, key+"={"+inline(nested)+"}")
				}
			case []any:
				if len(nested) > 0 {
					parts = append(parts, key+"=["+inline(nested)+"]")
				}
			default:
				parts = append(parts, key+"="+inline(nested))
			}
		}
		return strings.Join(parts, " ")
	case []any:
		parts := make([]string, len(v))
		for i := range v {
			parts[i] = inline(v[i])
		}
		return strings.Join(parts, ", ")
	case string:
		return plain(v)
	}
	return fmt.Sprint(value)
}

// plain quotes text holding control characters, so a file name cannot forge a
// line or drive the terminal.
func plain(text string) string {
	if strings.IndexFunc(text, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return strconv.Quote(text)
	}
	return text
}

func sortedKeys(fields map[string]any) []string {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
