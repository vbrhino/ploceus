package mcp

import (
	"context"
	"encoding/json"
	"reflect"

	"github.com/vbrhino/ploceus/internal/api"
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
	input := api.SchemaOf(reflect.TypeFor[In]())
	return tool{Name: name, Description: description, Annotations: h, InputSchema: input, OutputSchema: api.SchemaOf(reflect.TypeFor[Out]()),
		run: func(ctx context.Context, raw json.RawMessage) (any, error) {
			var in In
			if err := api.Decode(raw, &in, input["required"].([]string)); err != nil {
				return nil, refusal(err.Error())
			}
			return run(ctx, in)
		}}
}
