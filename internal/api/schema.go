package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"reflect"
	"strings"
)

// Described is a type that says itself what its JSON looks like.
type Described interface{ JSONSchema() map[string]any }

// SchemaOf describes a Go type as JSON Schema, so what a tool says and what it answers can't drift apart. A field
// without omitempty is required; the tags doc and enum explain it.
func SchemaOf(t reflect.Type) map[string]any {
	if t.Kind() != reflect.Pointer && t.Implements(reflect.TypeFor[Described]()) {
		return reflect.Zero(t).Interface().(Described).JSONSchema()
	}
	switch t.Kind() {
	case reflect.Pointer:
		return SchemaOf(t.Elem())
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int64:
		return map[string]any{"type": "integer"}
	case reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Slice:
		return map[string]any{"type": "array", "items": SchemaOf(t.Elem())}
	case reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": SchemaOf(t.Elem())}
	case reflect.Struct:
		properties, required := map[string]any{}, []string{}
		for name, f := range fields(t) {
			s := SchemaOf(f.Type)
			if doc := f.Tag.Get("doc"); doc != "" {
				s["description"] = doc
			}
			if enum := f.Tag.Get("enum"); enum != "" {
				s["enum"] = strings.Split(enum, ",")
			}
			properties[name] = s
			if !optional(f) {
				required = append(required, name)
			}
		}
		return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
	}
	return map[string]any{"type": "string"}
}

// fields are those of a struct as they are in JSON, those of an embedded struct among them.
func fields(t reflect.Type) iter.Seq2[string, reflect.StructField] {
	return func(yield func(string, reflect.StructField) bool) {
		for i := range t.NumField() {
			f := t.Field(i)
			tag := f.Tag.Get("json")
			name, _, _ := strings.Cut(tag, ",")
			switch {
			case tag == "-":
			case f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct:
				for name, inner := range fields(f.Type) {
					if !yield(name, inner) {
						return
					}
				}
			case f.IsExported():
				if name == "" {
					name = f.Name
				}
				if !yield(name, f) {
					return
				}
			}
		}
	}
}

func optional(f reflect.StructField) bool {
	_, options, _ := strings.Cut(f.Tag.Get("json"), ",")
	return options == "omitempty" || options == "omitzero"
}

// Decode refuses what the schema doesn't know: a misspelt argument that is ignored gives an answer to another question.
func Decode(raw json.RawMessage, into any, required []string) error {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		var kind *json.UnmarshalTypeError
		if errors.As(err, &kind) && kind.Field != "" {
			return Problem{http.StatusBadRequest, fmt.Sprintf("%s must be %s, not %s", kind.Field, SchemaOf(kind.Type)["type"], kind.Value)}
		}
		return Problem{http.StatusBadRequest, "invalid arguments: " + strings.TrimPrefix(err.Error(), "json: ")}
	}
	var given map[string]json.RawMessage
	_ = json.Unmarshal(raw, &given)
	for _, name := range required {
		if v := string(given[name]); v == "" || v == `""` || v == "null" {
			return Problem{http.StatusBadRequest, "missing argument: " + name}
		}
	}
	return nil
}
