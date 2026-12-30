package api

import (
	"strings"
	"testing"
)

// Catches: an id that isn't one and reaches the cluster; a run that isn't there answered as an error of the cluster or as
// stopped; an answer that doesn't say what happened; and a run restarted, or said not to be there.
func TestStopAndRestartOfARun(t *testing.T) {
	calls := world(t,
		`*"get -o json jobs -l ploceus.dev/run"*) echo '{"items":[{"metadata":{"name":"run-1","uid":"abcd1234-0000","resourceVersion":"1"},"spec":{"suspend":true}}]}';;`,
		`*"get -o json job run-1"*) echo '{"metadata":{"name":"run-1","labels":{"ploceus.dev/run":"shop"}}}';;`,
		`*"get -o json job "*) echo 'Error from server (NotFound): jobs.batch not found' >&2; exit 1;;`,
		`*"get -o json pods"*) echo '{"items":[]}';;`)
	server, _ := populated()
	server.Audit = &notes{}
	machine := &Service{Laptop: &laptop{}}
	for where, send := range map[string]func(string) (int, string){
		"server": func(body string) (int, string) {
			res := as(server, "shared", "POST", "/api/environments/alpha", body)
			return res.Code, res.Body.String()
		},
		"laptop": func(body string) (int, string) {
			res := ask(machine, "POST", "/api/environments/alpha", body)
			return res.Code, res.Body.String()
		},
	} {
		for _, c := range []struct {
			body, want string
			code       int
			deletes    bool
		}{
			{`{"action":"stop","run":"abcd1234"}`, "run abcd1234 is stopped before it started", 200, true},
			{`{"action":"stop","run":"00000000"}`, "there is no run 00000000 here", 404, false},
			{`{"action":"stop","run":"run-1"}`, "invalid run", 400, false},
			{`{"action":"stop","run":"abcd1234-0000"}`, "invalid run", 400, false},
			{`{"action":"stop","run":"ABCD1234"}`, "invalid run", 400, false},
			{`{"action":"restart","workload":"run-1"}`, "a run can't be restarted", 502, false},
			{`{"action":"restart","workload":"nothing"}`, `no workload "nothing" in alpha`, 502, false},
		} {
			calls()
			code, said := send(c.body)
			made := calls()
			if code != c.code || !strings.Contains(said, c.want) || strings.Contains(made, "delete --raw /apis/batch/") != c.deletes ||
				c.code == 400 && strings.Contains(made, " jobs ") {
				t.Errorf("%s %s: %d %s, calls %s", where, c.body, code, said, made)
			}
		}
	}
}
