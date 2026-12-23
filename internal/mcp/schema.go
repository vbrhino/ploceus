package mcp

import (
	"reflect"
	"strings"
)

// schemaOf describes a Go type as JSON Schema, so what a tool says and what it answers can't drift apart. A field
// without omitempty is required; the tags doc and enum explain it.
func schemaOf(t reflect.Type) map[string]any {
	if t == reflect.TypeFor[outside]() {
		text := map[string]any{"outside_text": map[string]any{"type": "string"}}
		return map[string]any{"type": "object", "properties": text, "required": []string{"outside_text"}, "additionalProperties": false}
	}
	switch t.Kind() {
	case reflect.Pointer:
		return schemaOf(t.Elem())
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int:
		return map[string]any{"type": "integer"}
	case reflect.Slice:
		return map[string]any{"type": "array", "items": schemaOf(t.Elem())}
	case reflect.Struct:
		properties, required := map[string]any{}, []string{}
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			name, options, _ := strings.Cut(f.Tag.Get("json"), ",")
			s := schemaOf(f.Type)
			if doc := f.Tag.Get("doc"); doc != "" {
				s["description"] = doc
			}
			if enum := f.Tag.Get("enum"); enum != "" {
				s["enum"] = strings.Split(enum, ",")
			}
			properties[name] = s
			if options != "omitempty" {
				required = append(required, name)
			}
		}
		return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
	}
	return map[string]any{"type": "string"}
}
