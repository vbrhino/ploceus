package mcp

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strings"
)

type tool struct {
	description string
	params      []string
	args        func(p map[string]string) []string
}

// Every tool runs this same binary with the developer's own credentials. Deleting is not offered.
var tools = map[string]tool{
	"check":  {"Is this project's ploceus.yaml valid?", []string{"dir"}, func(p map[string]string) []string { return []string{"check", p["dir"]} }},
	"deploy": {"Build a project and roll it out in an environment", []string{"dir", "namespace"}, func(p map[string]string) []string { return []string{"deploy", p["dir"], "-n", p["namespace"]} }},
	"status": {"Workloads and URLs of an environment", []string{"namespace"}, func(p map[string]string) []string { return []string{"status", "-n", p["namespace"]} }},
	"logs":   {"Last log lines of a workload", []string{"namespace", "workload"}, func(p map[string]string) []string { return []string{"logs", p["workload"], "-n", p["namespace"]} }},
	"sleep":  {"Scale an environment to zero", []string{"namespace"}, func(p map[string]string) []string { return []string{"sleep", "-n", p["namespace"]} }},
	"wake":   {"Queue a sleeping environment to wake; status shows the progress", []string{"namespace"}, func(p map[string]string) []string { return []string{"wake", "-n", p["namespace"], "--no-wait"} }},
}

func Serve(in io.Reader, out io.Writer) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	lines := bufio.NewScanner(in)
	lines.Buffer(nil, 4<<20)
	for lines.Scan() {
		var req struct {
			ID     any
			Method string
			Params struct {
				Name            string
				Arguments       map[string]string
				ProtocolVersion string
			}
		}
		if err := json.Unmarshal(lines.Bytes(), &req); err != nil || req.ID == nil {
			continue
		}
		reply := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		switch req.Method {
		case "initialize":
			reply["result"] = map[string]any{"protocolVersion": req.Params.ProtocolVersion,
				"capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "ploceus", "version": "0.1"}}
		case "ping":
			reply["result"] = map[string]any{}
		case "tools/list":
			reply["result"] = map[string]any{"tools": describeTools()}
		case "tools/call":
			reply["result"] = callTool(exe, req.Params.Name, req.Params.Arguments)
		default:
			reply["error"] = map[string]any{"code": -32601, "message": "unknown method"}
		}
		if err := encoder.Encode(reply); err != nil {
			return err
		}
	}
	return lines.Err()
}

func describeTools() (all []any) {
	for name, t := range tools {
		props := map[string]any{}
		for _, p := range t.params {
			props[p] = map[string]any{"type": "string"}
		}
		all = append(all, map[string]any{"name": name, "description": t.description,
			"inputSchema": map[string]any{"type": "object", "properties": props, "required": t.params}})
	}
	return all
}

func callTool(exe, name string, params map[string]string) map[string]any {
	result := func(text string, failed bool) map[string]any {
		return map[string]any{"isError": failed, "content": []any{map[string]any{"type": "text", "text": text}}}
	}
	t, ok := tools[name]
	if !ok {
		return result("unknown tool", true)
	}
	for _, p := range t.params {
		if params[p] == "" || strings.HasPrefix(params[p], "-") {
			return result("missing or invalid "+p, true)
		}
	}
	text, err := exec.Command(exe, t.args(params)...).CombinedOutput()
	return result(string(text), err != nil)
}
