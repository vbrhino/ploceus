package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

type tool struct {
	Name         string         `json:"name"`
	Description  string         `json:"description"`
	InputSchema  map[string]any `json:"inputSchema"`
	OutputSchema map[string]any `json:"outputSchema"`
	run          func(json.RawMessage) (any, error)
}

func define[In, Out any](name, description string, run func(In) (Out, error)) tool {
	input := schemaOf(reflect.TypeFor[In]())
	return tool{Name: name, Description: description, InputSchema: input, OutputSchema: schemaOf(reflect.TypeFor[Out]()),
		run: func(raw json.RawMessage) (any, error) {
			var in In
			if err := decode(raw, &in, input["required"].([]string)); err != nil {
				return nil, err
			}
			return run(in)
		}}
}

// decode refuses what the schema doesn't know: a misspelt argument that is ignored gives an answer to another question.
func decode(raw json.RawMessage, into any, required []string) error {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		var kind *json.UnmarshalTypeError
		if errors.As(err, &kind) && kind.Field != "" {
			return refusal(fmt.Sprintf("%s must be %s, not %s", kind.Field, schemaOf(kind.Type)["type"], kind.Value))
		}
		return refusal("invalid arguments: " + strings.TrimPrefix(err.Error(), "json: "))
	}
	var given map[string]json.RawMessage
	_ = json.Unmarshal(raw, &given)
	for _, name := range required {
		if v := string(given[name]); v == "" || v == `""` || v == "null" {
			return refusal("missing argument: " + name)
		}
	}
	return nil
}
