package mcp

// outside is text that somebody else wrote: logs, events, output of a deploy, content of a repository. In an answer it
// is always {"outside_text": "..."}. JSON escapes quotes and line ends, so the text can't end its own field.
type outside string

func (o outside) MarshalJSON() ([]byte, error) {
	return encode(map[string]string{"outside_text": string(o)}), nil
}
