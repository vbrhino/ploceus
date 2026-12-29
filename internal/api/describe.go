package api

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/vbrhino/ploceus/internal/people"
)

// rightMarks are the rights as docs/api.md shows them: the least of the columns of the table in the guide that has them.
// Who may use an open row shows the mark of its access.
var rightMarks = map[people.Right]string{
	people.RightEach: "each", people.RightCreate: "member", people.RightSee: "member", people.RightChange: "shared with them",
	people.RightOwn: "owner", people.RightTimes: "team admin", people.RightPeople: "team admin", people.RightPeopleList: "team admin",
	people.RightCatalog: "team admin", people.RightGlobal: "global admin",
}

// Describe gives the routes and their answers as Markdown, for docs/api.md.
func Describe(routes []Route) string {
	var out strings.Builder
	var answers []reflect.Type
	seen := map[reflect.Type]bool{}
	// name says what a type is, and notes the structs that need a table of their own.
	var name func(t reflect.Type) string
	name = func(t reflect.Type) string {
		switch t.Kind() {
		case reflect.Pointer:
			return name(t.Elem())
		case reflect.Slice:
			return "list of " + name(t.Elem())
		case reflect.Map:
			return "map of " + name(t.Elem())
		case reflect.Struct:
			if t.NumField() == 0 {
				return "empty object"
			}
			if !seen[t] {
				seen[t] = true
				answers = append(answers, t)
			}
			return fmt.Sprintf("[%s](#%s)", t.Name(), strings.ToLower(t.Name()))
		}
		return SchemaOf(t)["type"].(string)
	}
	out.WriteString("| Path | Action | Input | Answer | Marks | What |\n|---|---|---|---|---|---|\n")
	for _, r := range routes {
		var marks []string
		if r.Changes {
			marks = append(marks, "changes")
		}
		if r.Laptop {
			marks = append(marks, "laptop")
		}
		if r.Who != Approved {
			marks = append(marks, map[Access]string{SignedIn: "signed in", Anybody: "anybody"}[r.Who])
		}
		if mark := rightMarks[r.Right]; mark != "" {
			marks = append(marks, mark)
		}
		action := ""
		if r.Action != "" {
			action = "`" + r.Action + "`"
		}
		fmt.Fprintf(&out, "| `%s %s` | %s | %s | %s | %s | %s |\n", r.Method, r.Path, action, inputs(r.in), name(r.out), strings.Join(marks, ", "), r.About)
	}
	for i := 0; i < len(answers); i++ { // a table can add to the list
		fmt.Fprintf(&out, "\n### %s\n\n| Field | Type | |\n|---|---|---|\n", answers[i].Name())
		for field, f := range fields(answers[i]) {
			var notes []string
			if optional(f) {
				notes = append(notes, "may be left out")
			}
			if doc := f.Tag.Get("doc"); doc != "" {
				notes = append(notes, doc)
			}
			if enum := f.Tag.Get("enum"); enum != "" {
				notes = append(notes, "one of "+strings.ReplaceAll(enum, ",", ", "))
			}
			fmt.Fprintf(&out, "| `%s` | %s | %s |\n", field, name(f.Type), strings.Join(notes, "; "))
		}
	}
	return out.String()
}

// inputs lists the fields of a request by where they are.
func inputs(t reflect.Type) string {
	places := map[string][]string{}
	for _, f := range reflect.VisibleFields(t) {
		place, field := "path", f.Tag.Get("path")
		if field == "" {
			place, field = "query", f.Tag.Get("query")
		}
		if field == "" {
			tag := f.Tag.Get("json")
			if tag == "" || tag == "-" {
				continue
			}
			place = "body"
			field, _, _ = strings.Cut(tag, ",")
		}
		text := "`" + field + "`"
		if kind := SchemaOf(f.Type)["type"]; kind != "string" {
			text += fmt.Sprintf(" (%s)", kind)
		}
		if optional(f) {
			text += " (may be left out)"
		}
		places[place] = append(places[place], text)
	}
	var all []string
	for _, place := range []string{"path", "query", "body"} {
		if len(places[place]) > 0 {
			all = append(all, place+" "+strings.Join(places[place], ", "))
		}
	}
	return strings.Join(all, "; ")
}
