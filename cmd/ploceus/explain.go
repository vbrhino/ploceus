package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"unicode"

	"github.com/vbrhino/ploceus/internal/explain"
	"github.com/vbrhino/ploceus/internal/kube"
)

// say names, in the advice, the commands that whoever reads this has.
var say = explain.Words{Logs: "ploceus logs", Status: "ploceus status"}

// explainEnvironment says what keeps the environment from running. It answers a question, so problems are no error:
// only a look that failed is.
func explainEnvironment(out io.Writer, ns, workload string, asJSON bool) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	all, err := explain.Find(k, workload, say, math.MaxInt) // every log: nothing is left out here
	var none explain.Unknown
	if errors.As(err, &none) {
		return fmt.Errorf("%w; ploceus status lists them", none)
	}
	if err != nil {
		return err
	}
	if asJSON {
		return printExplainedJSON(out, all)
	}
	printExplained(out, ns, workload, all)
	return nil
}

func printExplained(out io.Writer, ns, workload string, all []explain.Problem) {
	if len(all) == 0 {
		asked := ""
		if workload != "" { // the rest of the environment wasn't looked at
			asked = " with " + workload
		}
		fmt.Fprintf(out, "nothing is wrong%s in %s\n", asked, ns)
		return
	}
	for i, p := range all {
		fmt.Fprintf(out, "%d. %s: %s\n", i+1, shown(p.Of), p.Cause)
		if p.Detail != "" {
			indented(out, "   ", shown(p.Detail))
		}
		fmt.Fprintf(out, "   Do: %s\n", p.Do)
		if p.Log != "" {
			fmt.Fprintln(out, "   Log:")
			indented(out, "     ", shown(p.Log))
		}
	}
}

// explained is "ploceus explain --json": the same problems with the names of the MCP tool, as plain texts.
type explained struct {
	Problems []explainedProblem `json:"problems"`
}

type explainedProblem struct {
	Cause  string `json:"cause"`
	Of     string `json:"of"`
	Do     string `json:"do"`
	Detail string `json:"detail,omitempty"`
	Log    string `json:"log,omitempty"`
}

func printExplainedJSON(out io.Writer, all []explain.Problem) error {
	a := explained{Problems: make([]explainedProblem, 0, len(all))}
	for _, p := range all {
		a.Problems = append(a.Problems, explainedProblem{p.Cause, shown(p.Of), p.Do, shown(p.Detail), shown(p.Log)})
	}
	e := json.NewEncoder(out)
	e.SetEscapeHTML(false) // the text of others comes through as it is, and stays inside its own field
	return e.Encode(a)
}

// indented prints what somebody else wrote, every line on its own.
func indented(out io.Writer, indent, text string) {
	for _, line := range strings.Split(text, "\n") {
		fmt.Fprintf(out, "%s%s\n", indent, line)
	}
}

// shown takes out what a terminal would obey, as kube.OneLine does, but leaves the lines of the text.
func shown(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case unicode.IsControl(r) && unicode.IsSpace(r):
			return ' ' // a tab or a carriage return moves the cursor
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, ""))
}
