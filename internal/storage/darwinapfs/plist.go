package darwinapfs

import (
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
)

type plistNode struct {
	XMLName xml.Name
	Text    string      `xml:",chardata"`
	Nodes   []plistNode `xml:",any"`
}

func parsePlist(data []byte) (map[string]any, error) {
	var root plistNode
	if err := xml.Unmarshal(data, &root); err != nil {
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
			if _, exists := m[key]; exists {
				return nil, fmt.Errorf("duplicate plist key %q", key)
			}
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
	case "string", "date":
		return strings.TrimSpace(node.Text), nil
	case "integer":
		value, err := strconv.ParseInt(strings.TrimSpace(node.Text), 10, 64)
		if err != nil {
			return nil, err
		}
		return value, nil
	case "real":
		value, err := strconv.ParseFloat(strings.TrimSpace(node.Text), 64)
		if err != nil {
			return nil, err
		}
		return value, nil
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "data":
		value, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, strings.NewReader(strings.TrimSpace(node.Text))))
		return value, err
	default:
		return nil, fmt.Errorf("unsupported plist element %q", node.XMLName.Local)
	}
}
