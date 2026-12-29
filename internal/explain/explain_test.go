package explain

import (
	"fmt"
	"strings"
	"testing"
)

// Catches: a service told before the database that it lacks.
func TestTheCauseComesBeforeWhatItCauses(t *testing.T) {
	all := []Problem{{Cause: "asleep", Of: "a"}, {Cause: "crash", Of: "shop"}, {Cause: "image", Of: "web"}, {Cause: "crash", Of: "postgres", forInfra: true}, {Cause: "missing_infra", Of: "shop"}}
	rank(all, Words{Logs: "the tool logs", Status: "status"})
	got := ""
	for _, p := range all {
		got += p.Of + ":" + p.Cause + " "
	}
	if got != "postgres:crash shop:missing_infra web:image shop:crash a:asleep " {
		t.Error(got)
	}
}

// Catches: advice that points at nothing, because the list and Words name the way to look further differently.
func TestTheAdvicePointsAtWordsThatExist(t *testing.T) {
	for _, r := range Advice {
		if got := (Words{}).Do(r.Cause); strings.Contains(got, "{{") {
			t.Errorf("%s: %q names a tool or command that Words hasn't", r.Cause, got)
		}
	}
}

// Catches: an early "Caused by" lost in a long log, and one line or many failures that fill the answer.
func TestTellingLines(t *testing.T) {
	log := "start\nerror 0 " + strings.Repeat("x", 500) + "\nCaused by: no such host db\n"
	for i := range 20 {
		log += fmt.Sprintf("error %d\n", i+1)
	}
	got := strings.Split(tellingLines(log+strings.Repeat("a\nb\n", 200)+"bye "+strings.Repeat("y", 500)), "\n")
	if len(got) != 24 || got[0] != "error 9" || got[11] != "error 20" || len(got[23]) != 243 {
		t.Errorf("%d lines, %q", len(got), got)
	}
	if got := tellingLines("Caused by: no such host db\n" + strings.Repeat("a\nb\n", 200)); !strings.HasPrefix(got, "Caused by: no such host db\n") {
		t.Errorf("%q", got)
	}
}
