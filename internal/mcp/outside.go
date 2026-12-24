package mcp

// outside is text that somebody else wrote: logs, events, output of a deploy, content of a repository. In an answer it
// is always {"outside_text": "..."}. JSON escapes quotes and line ends, so the text can't end its own field.
type outside string

// JSONSchema is how the schema of an answer describes such a text.
func (outside) JSONSchema() map[string]any {
	text := map[string]any{"outside_text": map[string]any{"type": "string"}}
	return map[string]any{"type": "object", "properties": text, "required": []string{"outside_text"}, "additionalProperties": false}
}

func (o outside) MarshalJSON() ([]byte, error) {
	return encode(map[string]string{"outside_text": string(o)}), nil
}
