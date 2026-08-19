package config

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type yamlLine struct {
	indent int
	text   string
	line   int
}

// parseYAML intentionally implements only the prescription schema's YAML
// subset. Keeping this parser closed avoids a runtime dependency and, more
// importantly, rejects aliases, tags, merge keys, and duplicate mappings whose
// expansion could hide desired state from review.
func parseYAML(data []byte) (any, error) {
	var lines []yamlLine
	for i, raw := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if strings.Contains(raw, "\t") {
			return nil, fmt.Errorf("line %d: tabs are not allowed", i+1)
		}
		trimmed := stripYAMLComment(raw)
		if strings.TrimSpace(trimmed) == "" || strings.TrimSpace(trimmed) == "---" {
			continue
		}
		indent := len(trimmed) - len(strings.TrimLeft(trimmed, " "))
		if indent%2 != 0 {
			return nil, fmt.Errorf("line %d: indentation must use two spaces", i+1)
		}
		text := strings.TrimSpace(trimmed)
		if strings.HasPrefix(text, "&") || strings.HasPrefix(text, "*") || strings.HasPrefix(text, "!") || strings.Contains(text, "<<:") {
			return nil, fmt.Errorf("line %d: YAML aliases, tags, and merges are not allowed", i+1)
		}
		lines = append(lines, yamlLine{indent: indent, text: text, line: i + 1})
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("empty YAML")
	}
	value, next, err := parseYAMLBlock(lines, 0, lines[0].indent)
	if err != nil {
		return nil, err
	}
	if next != len(lines) {
		return nil, fmt.Errorf("line %d: unexpected indentation", lines[next].line)
	}
	return value, nil
}

func parseYAMLBlock(lines []yamlLine, start, indent int) (any, int, error) {
	if lines[start].indent != indent {
		return nil, start, fmt.Errorf("line %d: unexpected indentation", lines[start].line)
	}
	if strings.HasPrefix(lines[start].text, "- ") || lines[start].text == "-" {
		return parseYAMLList(lines, start, indent)
	}
	return parseYAMLMap(lines, start, indent)
}

func parseYAMLMap(lines []yamlLine, start, indent int) (any, int, error) {
	out := map[string]any{}
	i := start
	for i < len(lines) && lines[i].indent == indent && !strings.HasPrefix(lines[i].text, "-") {
		key, raw, ok := splitYAMLPair(lines[i].text)
		if !ok || key == "" {
			return nil, i, fmt.Errorf("line %d: expected key: value", lines[i].line)
		}
		if _, exists := out[key]; exists {
			return nil, i, fmt.Errorf("line %d: duplicate key %q", lines[i].line, key)
		}
		i++
		if raw == "" {
			if i >= len(lines) || lines[i].indent <= indent {
				return nil, i, fmt.Errorf("line %d: key %q has no value", lines[i-1].line, key)
			}
			value, next, err := parseYAMLBlock(lines, i, lines[i].indent)
			if err != nil {
				return nil, i, err
			}
			out[key], i = value, next
		} else {
			value, err := parseYAMLScalar(raw)
			if err != nil {
				return nil, i, fmt.Errorf("line %d: %w", lines[i-1].line, err)
			}
			out[key] = value
		}
	}
	return out, i, nil
}

func parseYAMLList(lines []yamlLine, start, indent int) (any, int, error) {
	var out []any
	i := start
	for i < len(lines) && lines[i].indent == indent && (lines[i].text == "-" || strings.HasPrefix(lines[i].text, "- ")) {
		raw := strings.TrimSpace(strings.TrimPrefix(lines[i].text, "-"))
		lineNo := lines[i].line
		i++
		if raw == "" {
			if i >= len(lines) || lines[i].indent <= indent {
				return nil, i, fmt.Errorf("line %d: empty list item", lineNo)
			}
			value, next, err := parseYAMLBlock(lines, i, lines[i].indent)
			if err != nil {
				return nil, i, err
			}
			out, i = append(out, value), next
			continue
		}
		if key, valueRaw, ok := splitYAMLPair(raw); ok {
			item := map[string]any{}
			if valueRaw == "" {
				if i >= len(lines) || lines[i].indent <= indent {
					return nil, i, fmt.Errorf("line %d: key %q has no value", lineNo, key)
				}
				value, next, err := parseYAMLBlock(lines, i, lines[i].indent)
				if err != nil {
					return nil, i, err
				}
				item[key], i = value, next
			} else {
				value, err := parseYAMLScalar(valueRaw)
				if err != nil {
					return nil, i, err
				}
				item[key] = value
			}
			if i < len(lines) && lines[i].indent > indent && !strings.HasPrefix(lines[i].text, "-") {
				extraAny, next, err := parseYAMLMap(lines, i, lines[i].indent)
				if err != nil {
					return nil, i, err
				}
				for k, v := range extraAny.(map[string]any) {
					if _, exists := item[k]; exists {
						return nil, i, fmt.Errorf("line %d: duplicate key %q", lines[i].line, k)
					}
					item[k] = v
				}
				i = next
			}
			out = append(out, item)
			continue
		}
		value, err := parseYAMLScalar(raw)
		if err != nil {
			return nil, i, err
		}
		out = append(out, value)
	}
	return out, i, nil
}

func splitYAMLPair(s string) (string, string, bool) {
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		if quote != 0 {
			if s[i] == quote && (i == 0 || s[i-1] != '\\') {
				quote = 0
			}
			continue
		}
		if s[i] == '\'' || s[i] == '"' {
			quote = s[i]
			continue
		}
		if s[i] == ':' && (i+1 == len(s) || s[i+1] == ' ') {
			return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+1:]), true
		}
	}
	return "", "", false
}

func parseYAMLScalar(s string) (any, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "&") || strings.HasPrefix(s, "*") || strings.HasPrefix(s, "!") {
		return nil, fmt.Errorf("YAML aliases and tags are not allowed")
	}
	if strings.HasPrefix(s, "[") {
		if !strings.HasSuffix(s, "]") {
			return nil, fmt.Errorf("unterminated inline list")
		}
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" {
			return []any{}, nil
		}
		parts := splitInline(inner)
		result := make([]any, 0, len(parts))
		for _, part := range parts {
			value, err := parseYAMLScalar(part)
			if err != nil {
				return nil, err
			}
			result = append(result, value)
		}
		return result, nil
	}
	if strings.HasPrefix(s, "{") {
		var value any
		if err := rejectDuplicateJSONKeys([]byte(s)); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(s), &value); err != nil {
			return nil, fmt.Errorf("inline maps must be JSON: %w", err)
		}
		return value, nil
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var v string
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			return nil, err
		}
		return v, nil
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'"), nil
	}
	switch s {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "null", "~":
		return nil, nil
	}
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		return i, nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f, nil
	}
	return s, nil
}

func splitInline(s string) []string {
	var out []string
	start := 0
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		if quote != 0 {
			if s[i] == quote && s[i-1] != '\\' {
				quote = 0
			}
			continue
		}
		if s[i] == '\'' || s[i] == '"' {
			quote = s[i]
		} else if s[i] == ',' {
			out = append(out, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	return append(out, strings.TrimSpace(s[start:]))
}

func stripYAMLComment(s string) string {
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		if quote != 0 {
			if s[i] == quote && (i == 0 || s[i-1] != '\\') {
				quote = 0
			}
			continue
		}
		if s[i] == '\'' || s[i] == '"' {
			quote = s[i]
		} else if s[i] == '#' && (i == 0 || s[i-1] == ' ') {
			return strings.TrimRight(s[:i], " ")
		}
	}
	return strings.TrimRight(s, " ")
}
