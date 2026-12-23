package mcp

import (
	"bytes"
	"context"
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
	Annotations  hints          `json:"annotations"`
	run          func(context.Context, json.RawMessage) (any, error)
}

// hints go out in full: a client takes a missing destructiveHint as true.
type hints struct {
	ReadOnly    bool `json:"readOnlyHint"`
	Destructive bool `json:"destructiveHint"`
	Idempotent  bool `json:"idempotentHint"`
}

// The specification calls a change destructive unless it only adds.
var (
	reads   = hints{ReadOnly: true, Idempotent: true}
	adds    = hints{Idempotent: true}
	stops   = hints{Destructive: true, Idempotent: true}
	renewed = hints{Destructive: true}
)

func define[In, Out any](name, description string, h hints, run func(In) (Out, error)) tool {
	return defineWaiting(name, description, h, func(_ context.Context, in In) (Out, error) { return run(in) })
}

// defineWaiting is for a tool that waits, and has to end when nobody wants its answer any more.
func defineWaiting[In, Out any](name, description string, h hints, run func(context.Context, In) (Out, error)) tool {
	input := schemaOf(reflect.TypeFor[In]())
	return tool{Name: name, Description: description, Annotations: h, InputSchema: input, OutputSchema: schemaOf(reflect.TypeFor[Out]()),
		run: func(ctx context.Context, raw json.RawMessage) (any, error) {
			var in In
			if err := decode(raw, &in, input["required"].([]string)); err != nil {
				return nil, err
			}
			return run(ctx, in)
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
