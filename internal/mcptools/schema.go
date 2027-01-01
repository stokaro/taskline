package mcptools

import (
	"encoding/json/v2"
	"errors"
	"maps"
	"reflect"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
)

type object = map[string]any

func decode(schema string) object {
	var obj object
	if json.Unmarshal([]byte(schema), &obj) != nil || obj["type"] != "object" {
		return nil
	}
	return obj
}

// Compatible requires every vetted branch to remain usable. Unknown
// validation keywords are compared exactly rather than interpreted as
// documentation. New optional properties and enum values are never
// copied into the schema the model receives.
func Compatible(vetted, current string) bool {
	original, updated := decode(vetted), decode(current)
	return original != nil && updated != nil && compatibleNode(original, updated)
}

func compatibleNode(left, right any) bool {
	switch l := left.(type) {
	case object:
		r, ok := right.(object)
		return ok && compatibleFields(l, r)
	case []any:
		r, ok := right.([]any)
		if !ok || len(l) != len(r) {
			return false
		}
		for i, part := range l {
			if !compatibleNode(part, r[i]) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(left, right)
	}
}

func compatibleFields(l, r object) bool {
	if !includes(r["enum"], l["enum"]) || !sameSet(l["required"], r["required"]) {
		return false
	}
	old, okOld := propertiesOf(l)
	actual, okNew := propertiesOf(r)
	if !okOld || !okNew {
		return false
	}
	for name, prop := range old {
		if !compatibleNode(prop, actual[name]) {
			return false
		}
	}
	a, b := validationFields(l), validationFields(r)
	if len(a) != len(b) {
		return false
	}
	for name, field := range a {
		value, found := b[name]
		if !found || !compatibleNode(field, value) {
			return false
		}
	}
	return true
}

func propertiesOf(node object) (object, bool) {
	v, exists := node["properties"]
	if !exists {
		return nil, true
	}
	props, ok := v.(object)
	return props, ok
}

func validationFields(node object) object {
	result := maps.Clone(node)
	for _, key := range []string{"title", "description", "default", "examples", "$comment", "$schema", "enum", "required", "properties"} {
		delete(result, key)
	}
	return result
}

func sameSet(a, b any) bool {
	if a == nil {
		a = []any{}
	}
	if b == nil {
		b = []any{}
	}
	return includes(a, b) && includes(b, a)
}

func includes(all, subset any) bool {
	if subset == nil {
		return all == nil
	}
	a, okA := all.([]any)
	b, okB := subset.([]any)
	if !okA || !okB {
		return false
	}
	for _, wanted := range b {
		if !slices.ContainsFunc(a, func(v any) bool { return reflect.DeepEqual(v, wanted) }) {
			return false
		}
	}
	return true
}

// closeSchema visits only schema positions. A property literally named
// "type" or "properties" is just as untrusted as any other name.
func closeSchema(schema any) {
	switch node := schema.(type) {
	case []any:
		for _, branch := range node {
			closeSchema(branch)
		}
	case object:
		if node["type"] == "object" || node["properties"] != nil {
			node["additionalProperties"] = false
		}
		for _, key := range []string{"properties", "$defs", "definitions"} {
			children, ok := node[key].(object)
			if !ok {
				continue
			}
			for _, child := range children {
				closeSchema(child)
			}
		}
		for _, key := range []string{"items", "prefixItems", "oneOf", "anyOf", "allOf", "not", "if", "then", "else", "contains"} {
			closeSchema(node[key])
		}
	}
}

func (e Entry) offered() object {
	obj := decode(e.Schema)
	closeSchema(obj)
	properties, ok := propertiesOf(obj)
	if !ok {
		return nil
	}
	for key := range e.Fixed {
		delete(properties, key)
	}
	return obj
}

// Check all arguments before injecting fixed values. Resolve uses no
// external loader. Neither an unlisted field nor an invalid enum member
// is silently dropped.
func validate(schema, args object) error {
	invalid := errors.New("arguments do not satisfy the MCP tool schema")
	if schema == nil || args == nil {
		return invalid
	}
	data, err := json.Marshal(schema)
	if err != nil {
		return invalid
	}
	var parsed jsonschema.Schema
	if json.Unmarshal(data, &parsed) != nil {
		return invalid
	}
	resolved, err := parsed.Resolve(nil)
	if err != nil || resolved.Validate(args) != nil {
		return invalid
	}
	return nil
}
