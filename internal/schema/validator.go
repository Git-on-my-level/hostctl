package schema

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"
)

// This file is test support, not a runtime dependency: nothing under cmd/ or
// internal/app calls it. It exists as a non-test file only because two packages
// need it (internal/schema's own self-test and internal/config's agreement
// corpus), and Go cannot share helpers across packages from _test.go files.
//
// Validator is a deliberately minimal JSON Schema (draft 2020-12) engine that
// supports exactly the keyword set the bundled schemas use, and nothing more.
// It FAILS CLOSED: any keyword outside SupportedKeywords is reported by
// UnsupportedKeywords and rejected by Validate, so a future schema edit cannot
// silently outgrow the checker.

// Keyword classes. Every keyword the validator understands appears in exactly
// one of these tables; the union is the supported set.
var (
	// Annotations carry no assertion. "format" is listed here but date-time is
	// asserted (see checkFormat) because it is trivially checkable.
	annotationKeywords = map[string]bool{
		"$schema": true, "$id": true, "$comment": true, "title": true,
		"description": true, "default": true, "examples": true,
	}
	// Keywords whose value is a single subschema.
	subschemaKeywords = map[string]bool{
		"items": true, "additionalProperties": true,
		"if": true, "then": true, "else": true,
	}
	// Keywords whose value is a map of name -> subschema.
	subschemaMapKeywords = map[string]bool{
		"properties": true, "$defs": true,
	}
	// Keywords whose value is an array of subschemas.
	subschemaListKeywords = map[string]bool{
		"allOf": true, "anyOf": true, "oneOf": true,
	}
	// Keywords whose value is plain assertion data.
	assertionKeywords = map[string]bool{
		"$ref": true, "type": true, "required": true, "enum": true, "const": true,
		"pattern": true, "format": true, "minLength": true,
		"minimum": true, "maximum": true, "exclusiveMinimum": true,
		"minItems": true, "maxItems": true, "uniqueItems": true,
		"minProperties": true, "maxProperties": true,
	}
)

// SupportedKeywords returns the sorted keyword set this validator implements.
func SupportedKeywords() []string {
	out := []string{}
	for _, table := range []map[string]bool{annotationKeywords, subschemaKeywords, subschemaMapKeywords, subschemaListKeywords, assertionKeywords} {
		for keyword := range table {
			out = append(out, keyword)
		}
	}
	sort.Strings(out)
	return out
}

func keywordClass(keyword string) (string, bool) {
	switch {
	case annotationKeywords[keyword]:
		return "annotation", true
	case subschemaKeywords[keyword]:
		return "subschema", true
	case subschemaMapKeywords[keyword]:
		return "subschema-map", true
	case subschemaListKeywords[keyword]:
		return "subschema-list", true
	case assertionKeywords[keyword]:
		return "assertion", true
	}
	return "", false
}

// Validator holds every bundled schema document indexed by its $id.
type Validator struct {
	docs  map[string]map[string]any // $id -> document
	files map[string]string         // $id -> bundled file name
}

// NewValidator loads every bundled *.schema.json document.
func NewValidator() (*Validator, error) {
	paths, err := fs.Glob(bundled, "json/*.schema.json")
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	v := &Validator{docs: map[string]map[string]any{}, files: map[string]string{}}
	for _, path := range paths {
		data, err := bundled.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var doc map[string]any
		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		id, _ := doc["$id"].(string)
		if id == "" {
			return nil, fmt.Errorf("%s: missing $id", path)
		}
		name := strings.TrimPrefix(path, "json/")
		if existing, clash := v.files[id]; clash {
			return nil, fmt.Errorf("%s and %s share $id %s", existing, name, id)
		}
		v.docs[id] = doc
		v.files[id] = name
	}
	if len(v.docs) == 0 {
		return nil, fmt.Errorf("no bundled schemas")
	}
	return v, nil
}

// IDs returns the sorted $id of every loaded schema document.
func (v *Validator) IDs() []string {
	out := make([]string, 0, len(v.docs))
	for id := range v.docs {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// File returns the bundled file name backing a schema $id.
func (v *Validator) File(id string) string { return v.files[id] }

// UnsupportedKeywords walks every bundled schema and reports any keyword outside
// the supported set, plus any $ref that cannot be resolved. An empty result is
// the fail-closed guarantee: the validator covers the whole bundled surface.
func (v *Validator) UnsupportedKeywords() []string {
	var findings []string
	for _, id := range v.IDs() {
		doc := v.docs[id]
		findings = append(findings, v.surveySchema(doc, doc, v.files[id], "#")...)
	}
	sort.Strings(findings)
	return findings
}

func (v *Validator) surveySchema(root map[string]any, schema any, file, pointer string) []string {
	var findings []string
	switch node := schema.(type) {
	case bool:
		return nil
	case map[string]any:
		for _, keyword := range sortedKeys(node) {
			class, ok := keywordClass(keyword)
			if !ok {
				findings = append(findings, fmt.Sprintf("%s: unsupported keyword %q at %s", file, keyword, pointer))
				continue
			}
			value := node[keyword]
			switch class {
			case "subschema":
				findings = append(findings, v.surveySchema(root, value, file, pointer+"/"+keyword)...)
			case "subschema-map":
				members, ok := value.(map[string]any)
				if !ok {
					findings = append(findings, fmt.Sprintf("%s: %q must be an object at %s", file, keyword, pointer))
					continue
				}
				for _, name := range sortedKeys(members) {
					findings = append(findings, v.surveySchema(root, members[name], file, pointer+"/"+keyword+"/"+name)...)
				}
			case "subschema-list":
				members, ok := value.([]any)
				if !ok {
					findings = append(findings, fmt.Sprintf("%s: %q must be an array at %s", file, keyword, pointer))
					continue
				}
				for i, member := range members {
					findings = append(findings, v.surveySchema(root, member, file, fmt.Sprintf("%s/%s/%d", pointer, keyword, i))...)
				}
			case "assertion":
				if keyword == "$ref" {
					ref, _ := value.(string)
					if _, _, err := v.resolve(root, ref); err != nil {
						findings = append(findings, fmt.Sprintf("%s: %v at %s", file, err, pointer))
					}
				}
			}
		}
	default:
		findings = append(findings, fmt.Sprintf("%s: schema at %s must be an object or boolean", file, pointer))
	}
	return findings
}

// resolve follows a $ref. Two forms exist in the bundle: an internal JSON
// pointer ("#/$defs/name") and a cross-file reference by $id ("hostctl/...").
// A cross-file ref changes the root document used for further internal refs.
func (v *Validator) resolve(root map[string]any, ref string) (map[string]any, any, error) {
	if ref == "" {
		return nil, nil, fmt.Errorf("empty $ref")
	}
	if strings.HasPrefix(ref, "#") {
		pointer := strings.TrimPrefix(ref, "#")
		if pointer == "" {
			return root, root, nil
		}
		if !strings.HasPrefix(pointer, "/") {
			return nil, nil, fmt.Errorf("unsupported $ref %q", ref)
		}
		var current any = root
		for _, token := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
			token = strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
			object, ok := current.(map[string]any)
			if !ok {
				return nil, nil, fmt.Errorf("unresolvable $ref %q", ref)
			}
			next, ok := object[token]
			if !ok {
				return nil, nil, fmt.Errorf("unresolvable $ref %q", ref)
			}
			current = next
		}
		return root, current, nil
	}
	doc, ok := v.docs[ref]
	if !ok {
		return nil, nil, fmt.Errorf("unresolvable cross-file $ref %q", ref)
	}
	return doc, doc, nil
}

// ValidateJSON decodes data and validates it against the schema named by $id.
// It returns one message per violation; an empty result means the document is
// accepted.
func (v *Validator) ValidateJSON(schemaID string, data []byte) []string {
	var instance any
	if err := json.Unmarshal(data, &instance); err != nil {
		return []string{fmt.Sprintf("$: invalid JSON: %v", err)}
	}
	return v.Validate(schemaID, instance)
}

// Validate checks a decoded instance against the schema named by $id.
func (v *Validator) Validate(schemaID string, instance any) []string {
	doc, ok := v.docs[schemaID]
	if !ok {
		return []string{fmt.Sprintf("$: unknown schema $id %q", schemaID)}
	}
	return v.apply(doc, doc, instance, "$")
}

func (v *Validator) apply(root map[string]any, schema any, instance any, path string) []string {
	switch node := schema.(type) {
	case bool:
		if node {
			return nil
		}
		return []string{fmt.Sprintf("%s: value is not allowed here", path)}
	case map[string]any:
		return v.applyObject(root, node, instance, path)
	default:
		return []string{fmt.Sprintf("%s: malformed subschema", path)}
	}
}

func (v *Validator) applyObject(root map[string]any, schema map[string]any, instance any, path string) []string {
	var errs []string
	for _, keyword := range sortedKeys(schema) {
		if _, ok := keywordClass(keyword); !ok {
			// Fail closed: never accept an instance under a keyword we do not
			// implement, even if the survey test was somehow skipped.
			errs = append(errs, fmt.Sprintf("%s: unsupported schema keyword %q", path, keyword))
		}
	}
	if len(errs) != 0 {
		return errs
	}
	if ref, ok := schema["$ref"].(string); ok {
		refRoot, refSchema, err := v.resolve(root, ref)
		if err != nil {
			return []string{fmt.Sprintf("%s: %v", path, err)}
		}
		errs = append(errs, v.apply(refRoot, refSchema, instance, path)...)
	}
	if want, ok := schema["type"]; ok {
		if err := checkType(want, instance, path); err != "" {
			// A type mismatch makes every other assertion noise.
			return append(errs, err)
		}
	}
	if want, ok := schema["const"]; ok && !jsonEqual(want, instance) {
		errs = append(errs, fmt.Sprintf("%s: value %v is not the required constant %v", path, instance, want))
	}
	if raw, ok := schema["enum"]; ok {
		options, _ := raw.([]any)
		matched := false
		for _, option := range options {
			if jsonEqual(option, instance) {
				matched = true
				break
			}
		}
		if !matched {
			errs = append(errs, fmt.Sprintf("%s: value %v is not one of %v", path, instance, options))
		}
	}
	errs = append(errs, v.applyCombinators(root, schema, instance, path)...)

	switch typed := instance.(type) {
	case string:
		errs = append(errs, checkString(schema, typed, path)...)
	case float64:
		errs = append(errs, checkNumber(schema, typed, path)...)
	case []any:
		errs = append(errs, v.checkArray(root, schema, typed, path)...)
	case map[string]any:
		errs = append(errs, v.checkObject(root, schema, typed, path)...)
	}
	return errs
}

func (v *Validator) applyCombinators(root map[string]any, schema map[string]any, instance any, path string) []string {
	var errs []string
	if raw, ok := schema["allOf"]; ok {
		members, _ := raw.([]any)
		for _, member := range members {
			errs = append(errs, v.apply(root, member, instance, path)...)
		}
	}
	if raw, ok := schema["anyOf"]; ok {
		members, _ := raw.([]any)
		matched := false
		for _, member := range members {
			if len(v.apply(root, member, instance, path)) == 0 {
				matched = true
				break
			}
		}
		if !matched {
			errs = append(errs, fmt.Sprintf("%s: value matches no anyOf branch", path))
		}
	}
	if raw, ok := schema["oneOf"]; ok {
		members, _ := raw.([]any)
		matches := 0
		for _, member := range members {
			if len(v.apply(root, member, instance, path)) == 0 {
				matches++
			}
		}
		if matches != 1 {
			errs = append(errs, fmt.Sprintf("%s: value matches %d oneOf branches, want exactly 1", path, matches))
		}
	}
	if condition, ok := schema["if"]; ok {
		branch := "then"
		if len(v.apply(root, condition, instance, path)) != 0 {
			branch = "else"
		}
		if consequent, present := schema[branch]; present {
			errs = append(errs, v.apply(root, consequent, instance, path)...)
		}
	}
	return errs
}

func checkString(schema map[string]any, value, path string) []string {
	var errs []string
	if raw, ok := schema["minLength"]; ok {
		if minimum, ok := raw.(float64); ok && float64(len([]rune(value))) < minimum {
			errs = append(errs, fmt.Sprintf("%s: string is shorter than minLength %v", path, minimum))
		}
	}
	if raw, ok := schema["pattern"]; ok {
		expression, _ := raw.(string)
		matcher, err := regexp.Compile(expression)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: schema pattern %q does not compile: %v", path, expression, err))
		} else if !matcher.MatchString(value) {
			errs = append(errs, fmt.Sprintf("%s: %q does not match pattern %q", path, value, expression))
		}
	}
	if raw, ok := schema["format"]; ok {
		if err := checkFormat(raw, value, path); err != "" {
			errs = append(errs, err)
		}
	}
	return errs
}

// checkFormat asserts only the formats that are trivially checkable. Every other
// format stays a pure annotation, as draft 2020-12 permits.
func checkFormat(raw any, value, path string) string {
	name, _ := raw.(string)
	if name != "date-time" {
		return ""
	}
	if _, err := time.Parse(time.RFC3339, value); err != nil {
		return fmt.Sprintf("%s: %q is not an RFC 3339 date-time", path, value)
	}
	return ""
}

func checkNumber(schema map[string]any, value float64, path string) []string {
	var errs []string
	if raw, ok := schema["minimum"]; ok {
		if bound, ok := raw.(float64); ok && value < bound {
			errs = append(errs, fmt.Sprintf("%s: %v is below minimum %v", path, value, bound))
		}
	}
	if raw, ok := schema["exclusiveMinimum"]; ok {
		if bound, ok := raw.(float64); ok && value <= bound {
			errs = append(errs, fmt.Sprintf("%s: %v is not above exclusiveMinimum %v", path, value, bound))
		}
	}
	if raw, ok := schema["maximum"]; ok {
		if bound, ok := raw.(float64); ok && value > bound {
			errs = append(errs, fmt.Sprintf("%s: %v is above maximum %v", path, value, bound))
		}
	}
	return errs
}

func (v *Validator) checkArray(root map[string]any, schema map[string]any, value []any, path string) []string {
	var errs []string
	if raw, ok := schema["minItems"]; ok {
		if bound, ok := raw.(float64); ok && float64(len(value)) < bound {
			errs = append(errs, fmt.Sprintf("%s: array has %d items, minItems is %v", path, len(value), bound))
		}
	}
	if raw, ok := schema["maxItems"]; ok {
		if bound, ok := raw.(float64); ok && float64(len(value)) > bound {
			errs = append(errs, fmt.Sprintf("%s: array has %d items, maxItems is %v", path, len(value), bound))
		}
	}
	if unique, ok := schema["uniqueItems"].(bool); ok && unique {
		seen := map[string]bool{}
		for _, item := range value {
			key := canonicalKey(item)
			if seen[key] {
				errs = append(errs, fmt.Sprintf("%s: array items are not unique (%s)", path, key))
				break
			}
			seen[key] = true
		}
	}
	if items, ok := schema["items"]; ok {
		for i, item := range value {
			errs = append(errs, v.apply(root, items, item, fmt.Sprintf("%s/%d", path, i))...)
		}
	}
	return errs
}

func (v *Validator) checkObject(root map[string]any, schema map[string]any, value map[string]any, path string) []string {
	var errs []string
	if raw, ok := schema["minProperties"]; ok {
		if bound, ok := raw.(float64); ok && float64(len(value)) < bound {
			errs = append(errs, fmt.Sprintf("%s: object has %d members, minProperties is %v", path, len(value), bound))
		}
	}
	if raw, ok := schema["maxProperties"]; ok {
		if bound, ok := raw.(float64); ok && float64(len(value)) > bound {
			errs = append(errs, fmt.Sprintf("%s: object has %d members, maxProperties is %v", path, len(value), bound))
		}
	}
	if raw, ok := schema["required"]; ok {
		names, _ := raw.([]any)
		for _, rawName := range names {
			name, _ := rawName.(string)
			if _, present := value[name]; !present {
				errs = append(errs, fmt.Sprintf("%s: missing required member %q", path, name))
			}
		}
	}
	properties, _ := schema["properties"].(map[string]any)
	for _, name := range sortedKeys(value) {
		if subschema, ok := properties[name]; ok {
			errs = append(errs, v.apply(root, subschema, value[name], path+"/"+name)...)
			continue
		}
		additional, present := schema["additionalProperties"]
		if !present {
			continue
		}
		if allowed, isBool := additional.(bool); isBool {
			if !allowed {
				errs = append(errs, fmt.Sprintf("%s: unknown member %q", path, name))
			}
			continue
		}
		errs = append(errs, v.apply(root, additional, value[name], path+"/"+name)...)
	}
	return errs
}

func checkType(want any, instance any, path string) string {
	actual := jsonTypeOf(instance)
	var names []string
	switch typed := want.(type) {
	case string:
		names = []string{typed}
	case []any:
		for _, name := range typed {
			text, _ := name.(string)
			names = append(names, text)
		}
	default:
		return fmt.Sprintf("%s: malformed type keyword", path)
	}
	for _, name := range names {
		if name == actual || (name == "number" && actual == "integer") {
			return ""
		}
	}
	return fmt.Sprintf("%s: value is %s, want %s", path, actual, strings.Join(names, "|"))
}

func jsonTypeOf(instance any) string {
	switch typed := instance.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case float64:
		if !math.IsInf(typed, 0) && !math.IsNaN(typed) && math.Trunc(typed) == typed {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "unknown"
}

func jsonEqual(left, right any) bool { return reflect.DeepEqual(left, right) }

func canonicalKey(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(data)
}

func sortedKeys(object map[string]any) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
