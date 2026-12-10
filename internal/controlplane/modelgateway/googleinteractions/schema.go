package googleinteractions

import (
	"encoding/json"
	"strconv"
	"strings"
)

// cleanSchema normalizes a JSON Schema map for Google Interactions function declarations.
// Unknown JSON Schema keywords are stripped, nullable unions collapse to their first
// non-null branch, enums are coerced to strings, and integer limits written as strings
// are parsed. Follows omp (packages/ai/src/utils/schema.ts) and Hypomnema's antigravity
// schema cleaner (internal/controlplane/modelgateway/antigravity/schema.go).

var refusedSchemaKeywords = []string{
	"exclusiveMinimum", "exclusiveMaximum", "format", "multipleOf",
	"uniqueItems", "contains", "unevaluatedProperties", "unevaluatedItems", "contentSchema",
	"default", "examples", "$schema", "$defs", "definitions", "const", "$ref", "$comment", "$id", "$anchor",
	"deprecated", "readOnly", "writeOnly",
	"additionalItems", "additionalProperties", "propertyNames", "patternProperties", "enumDescriptions",
	"allOf", "not", "dependencies", "dependentSchemas", "dependentRequired",
	"title", "optional", "if", "then", "else", "contentMediaType", "contentEncoding",
	"errorMessage", "errorMessages", "markdownDescription", "minProperties", "maxProperties",
}

var integerLimitKeywords = []string{
	"minLength", "maxLength", "minItems", "maxItems", "minimum", "maximum",
}

func cleanSchema(schema map[string]any) map[string]any {
	if schema == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}

	out := cloneMap(schema)
	stripSchemaKeywords(out)

	// Collapse anyOf/oneOf to the first non-null branch.
	for _, union := range []string{"anyOf", "oneOf"} {
		if branches, ok := out[union].([]any); ok {
			for _, raw := range branches {
				if branch, ok := raw.(map[string]any); ok && branch["type"] != "null" {
					for key, value := range branch {
						out[key] = value
					}

					break
				}
			}
		}

		delete(out, union)
	}

	stripSchemaKeywords(out)

	if types, ok := out["type"].([]any); ok {
		out["type"] = "string"

		for _, raw := range types {
			if t, ok := raw.(string); ok && t != "null" {
				out["type"] = t

				break
			}
		}
	}

	cleanSchemaEnum(out)

	if tuple, ok := out["prefixItems"].([]any); ok && out["items"] == nil && len(tuple) > 0 {
		out["items"] = tuple[0]
	}

	delete(out, "prefixItems")

	properties, _ := out["properties"].(map[string]any)
	if properties != nil {
		if out["type"] == nil {
			out["type"] = "object"
		}

		cleanedProps := make(map[string]any, len(properties))
		for name, raw := range properties {
			if prop, ok := raw.(map[string]any); ok {
				cleanedProps[name] = cleanSchema(prop)
			}
		}

		out["properties"] = cleanedProps
		properties = cleanedProps
	}

	if out["type"] == "array" {
		items, _ := out["items"].(map[string]any)
		if items == nil {
			items = map[string]any{"type": "string"}
		} else {
			items = cleanSchema(items)
		}

		out["items"] = items
	}

	cleanSchemaRequired(out, properties)

	if len(out) == 0 {
		out["type"] = "object"
		out["properties"] = map[string]any{}
	}

	return out
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}

	return out
}

func stripSchemaKeywords(schema map[string]any) {
	for _, key := range refusedSchemaKeywords {
		delete(schema, key)
	}

	for key := range schema {
		if strings.HasPrefix(key, "x-") {
			delete(schema, key)
		}
	}

	for _, key := range integerLimitKeywords {
		if text, ok := schema[key].(string); ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64); err == nil {
				schema[key] = n
			} else {
				delete(schema, key)
			}
		}
	}
}

func cleanSchemaEnum(schema map[string]any) {
	values, ok := schema["enum"].([]any)
	if !ok {
		return
	}

	texts := make([]string, 0, len(values))

	for _, value := range values {
		text, isText := value.(string)
		if !isText {
			encoded, err := json.Marshal(value)
			if err != nil {
				continue
			}

			text = string(encoded)
		}

		if text != "" {
			texts = append(texts, text)
		}
	}

	if len(texts) == 0 {
		delete(schema, "enum")

		return
	}

	schema["enum"] = texts
	schema["type"] = "string"
}

func cleanSchemaRequired(schema, properties map[string]any) {
	names, _ := schema["required"].([]any)
	kept := make([]string, 0, len(names))

	for _, raw := range names {
		if name, ok := raw.(string); ok && properties[name] != nil {
			kept = append(kept, name)
		}
	}

	if len(kept) == 0 {
		delete(schema, "required")

		return
	}

	schema["required"] = kept
}
