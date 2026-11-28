// Package schema validates JSON values against a small subset of JSON
// Schema: type, properties, required, additionalProperties (false only),
// items, enum, minItems and maxLength. It is used for model-step outputs.
package schema

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// Schema is the supported JSON Schema subset.
type Schema struct {
	Type                 string             `json:"type,omitempty"`
	Description          string             `json:"description,omitempty"`
	Properties           map[string]*Schema `json:"properties,omitempty"`
	Required             []string           `json:"required,omitempty"`
	AdditionalProperties *bool              `json:"additionalProperties,omitempty"`
	Items                *Schema            `json:"items,omitempty"`
	Enum                 []any              `json:"enum,omitempty"`
	MinItems             *int               `json:"minItems,omitempty"`
	MaxLength            *int               `json:"maxLength,omitempty"`
}

var knownKeys = map[string]bool{
	"type": true, "description": true, "properties": true, "required": true,
	"additionalProperties": true, "items": true, "enum": true, "minItems": true,
	"maxLength": true, "title": true,
}

var knownTypes = map[string]bool{
	"object": true, "array": true, "string": true, "number": true,
	"integer": true, "boolean": true, "null": true,
}

// Parse parses raw and rejects keywords outside the supported subset, so a
// schema never silently validates less than its author expects.
func Parse(raw json.RawMessage) (*Schema, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("schema is empty")
	}
	if err := checkKeys(raw, "$"); err != nil {
		return nil, err
	}
	var s Schema
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("invalid schema: %w", err)
	}
	return &s, nil
}

func checkKeys(raw json.RawMessage, path string) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("%s: schema must be an object", path)
	}
	for k, v := range m {
		if !knownKeys[k] {
			return fmt.Errorf("%s: unsupported schema keyword %q", path, k)
		}
		switch k {
		case "type":
			var t string
			if json.Unmarshal(v, &t) != nil || !knownTypes[t] {
				return fmt.Errorf("%s: unsupported type %s", path, string(v))
			}
		case "properties":
			var props map[string]json.RawMessage
			if err := json.Unmarshal(v, &props); err != nil {
				return fmt.Errorf("%s.properties must be an object", path)
			}
			for name, p := range props {
				if err := checkKeys(p, path+"."+name); err != nil {
					return err
				}
			}
		case "items":
			if err := checkKeys(v, path+"[]"); err != nil {
				return err
			}
		case "additionalProperties":
			var b bool
			if json.Unmarshal(v, &b) != nil {
				return fmt.Errorf("%s: additionalProperties must be a boolean", path)
			}
		}
	}
	return nil
}

// Validate checks v (decoded with encoding/json into any) against s.
func (s *Schema) Validate(v any) error {
	return s.validate(v, "$")
}

func (s *Schema) validate(v any, path string) error {
	if len(s.Enum) > 0 {
		ok := false
		for _, e := range s.Enum {
			if reflect.DeepEqual(normalize(e), normalize(v)) {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("%s: value is not one of the allowed values", path)
		}
	}
	switch s.Type {
	case "":
		return nil
	case "object":
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: expected object, got %s", path, kind(v))
		}
		for _, r := range s.Required {
			if _, ok := m[r]; !ok {
				return fmt.Errorf("%s: missing required property %q", path, r)
			}
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			ps, ok := s.Properties[k]
			if !ok {
				if s.AdditionalProperties != nil && !*s.AdditionalProperties {
					return fmt.Errorf("%s: unexpected property %q", path, k)
				}
				continue
			}
			if err := ps.validate(m[k], path+"."+k); err != nil {
				return err
			}
		}
	case "array":
		a, ok := v.([]any)
		if !ok {
			return fmt.Errorf("%s: expected array, got %s", path, kind(v))
		}
		if s.MinItems != nil && len(a) < *s.MinItems {
			return fmt.Errorf("%s: expected at least %d items", path, *s.MinItems)
		}
		if s.Items != nil {
			for i, e := range a {
				if err := s.Items.validate(e, fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
		}
	case "string":
		str, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s: expected string, got %s", path, kind(v))
		}
		if s.MaxLength != nil && len([]rune(str)) > *s.MaxLength {
			return fmt.Errorf("%s: string longer than %d characters", path, *s.MaxLength)
		}
	case "number":
		if _, ok := v.(float64); !ok {
			return fmt.Errorf("%s: expected number, got %s", path, kind(v))
		}
	case "integer":
		f, ok := v.(float64)
		if !ok || f != float64(int64(f)) {
			return fmt.Errorf("%s: expected integer, got %s", path, kind(v))
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("%s: expected boolean, got %s", path, kind(v))
		}
	case "null":
		if v != nil {
			return fmt.Errorf("%s: expected null, got %s", path, kind(v))
		}
	}
	return nil
}

func normalize(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func kind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	}
	return fmt.Sprintf("%T", v)
}

// Example builds a deterministic value that satisfies s. The fake model
// provider uses it; hint is folded into generated strings.
func (s *Schema) Example(hint string) any {
	if len(s.Enum) > 0 {
		return s.Enum[0]
	}
	switch s.Type {
	case "object":
		m := map[string]any{}
		names := make([]string, 0, len(s.Properties))
		for k := range s.Properties {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			m[k] = s.Properties[k].Example(hint)
		}
		return m
	case "array":
		if s.Items == nil {
			return []any{}
		}
		n := 1
		if s.MinItems != nil && *s.MinItems > n {
			n = *s.MinItems
		}
		out := make([]any, n)
		for i := range out {
			out[i] = s.Items.Example(hint)
		}
		return out
	case "string":
		str := strings.TrimSpace(hint)
		if s.MaxLength != nil && len([]rune(str)) > *s.MaxLength {
			str = string([]rune(str)[:*s.MaxLength])
		}
		return str
	case "number", "integer":
		return 0
	case "boolean":
		return false
	case "null":
		return nil
	}
	return hint
}
