package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/people"
)

const jobID = "d0123456789-10"

// aJob is one of the environment alpha, or of the one before it with the same name.
func aJob(name, uid, more string) string {
	return `{"metadata":{"name":"` + name + `","labels":{"ploceus.dev/environment":"alpha","ploceus.dev/environment-uid":"` + uid + `"},
		"annotations":{"ploceus.dev/repo":"shop","ploceus.dev/kind":"deploy","ploceus.dev/by":"alice","ploceus.dev/started":"2030-01-01T10:00:05Z"}}` + more + `}`
}

// withJobs is a server with a Job that builds, after a fetch that ended. put writes a file that the fake reads.
func withJobs(t *testing.T) (s *Service, calls func() string, put func(name, text string)) {
	calls = cluster(t, `*"get -o json namespaces -l"*) echo '{"items":[{"metadata":{"name":"alpha","uid":"1234abcd-0000"}},{"metadata":{"name":"beta","uid":"5678abcd-0000"}}]}';;`,
		`*"get -o json job d0123456789-7"*) echo 'Error from server (NotFound): jobs.batch not found' >&2; exit 1;;`,
		`*"get -o json job "*) [ -e "$PLOCEUS_HOME/gone" ] && { echo 'Error from server (NotFound): jobs.batch not found' >&2; exit 1; }; [ -e "$PLOCEUS_HOME/going" ] && mv "$PLOCEUS_HOME/going" "$PLOCEUS_HOME/gone"; cat "$PLOCEUS_HOME/job";;`,
		`*" get -o json configmap ploceus-deploys"*) cat "$PLOCEUS_HOME/entries";;`,
		`*"get -o json jobs -l"*) cat "$PLOCEUS_HOME/jobs";;`,
		`*"get -o json pods -l"*) cat "$PLOCEUS_HOME/pods";;`,
		`*" logs shop-pod -c fetch "*) cat "$PLOCEUS_HOME/fetch";;`,
		`*" logs shop-pod -c build "*) cat "$PLOCEUS_HOME/build";;`)
	t.Setenv("PLOCEUS_JOB_IMAGE", "platform")
	t.Setenv("PLOCEUS_BUILDCTL_IMAGE", "moby/buildkit")
	dir := os.Getenv("PLOCEUS_HOME")
	put = func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("job", aJob(jobID, "1234abcd-0000", ""))
	put("pods", `{"items":[{"metadata":{"name":"shop-pod","labels":{"job-name":"`+jobID+`"}},"status":{"initContainerStatuses":[
		{"name":"build","state":{"running":{}}},{"name":"fetch","state":{"terminated":{"exitCode":0}}},{"name":"tools","state":{"waiting":{}}}]}}]}`)
	put("fetch", "fetched\n")
	return served(), calls, put
}

func logFrom(t *testing.T, s *Service, from string) JobLog {
	t.Helper()
	s.recent.drop() // as two seconds later
	res := ask(s, "GET", "/api/jobs/"+jobID+"?from="+from, "")
	var log JobLog
	if err := json.Unmarshal(res.Body.Bytes(), &log); err != nil {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	return log
}

// Catches: lines that are lost or shown twice where one container follows another, a character cut in half, a container
// that ended and is read again every time, and a position past the end that breaks.
func TestTheLogIsOneText(t *testing.T) {
	s, calls, put := withJobs(t)
	put("build", "a€\xe2\x82") // the second sign is only partly there
	first := logFrom(t, s, "0")
	if first.Text != "fetched\na€" || first.Next != len("fetched\na€") || !first.Running {
		t.Errorf("%+v", first)
	}
	calls()
	put("build", "a€€!\n")
	if got := logFrom(t, s, "12"); got.Text != "€!\n" || got.Next != len("fetched\na€€!\n") {
		t.Errorf("%+v", got)
	}
	if made := calls(); strings.Contains(made, "-c fetch") {
		t.Errorf("read again:\n%s", made)
	}
	if got := logFrom(t, s, "10"); got.Text != "€€!\n" { // in the middle of a character
		t.Errorf("%+v", got)
	}
	if got := logFrom(t, s, "900"); got.Text != "" || got.Next != len("fetched\na€€!\n") {
		t.Errorf("%+v", got)
	}
}

// Catches: a check that looks at the environment of the request and not at that of the Job, so that somebody reads or
// ends what is deployed elsewhere, or in the environment that had this name before.
func TestTheJobOfAnotherEnvironmentIsNotGiven(t *testing.T) {
	cancel := `{"action":"cancel","job":"` + jobID + `"}`
	read := func(s *Service) int { return ask(s, "GET", "/api/jobs/"+jobID, "").Code }
	for name, c := range map[string]struct {
		uid, path string
		refused   bool
		status    int
	}{
		"of the one before":   {"0000ffff-0000", "alpha", false, 404},
		"under another name":  {"1234abcd-0000", "beta", false, 404},
		"that may not be had": {"1234abcd-0000", "alpha", true, 404},
	} {
		t.Run(name, func(t *testing.T) {
			s, calls, put := withJobs(t)
			put("job", aJob(jobID, c.uid, ""))
			put("jobs", `{"items":[`+aJob(jobID, c.uid, "")+`]}`)
			// beta is an environment too: only the Job says that it isn't the one meant.
			put("kubectl", strings.Replace(string(mustRead(t, "kubectl")), `case "$*" in`, `case "$*" in
  *"get -o json namespace beta"*) echo '{"metadata":{"name":"beta","labels":{"ploceus.dev/env":"true"}}}';;`, 1))
			if c.refused {
				was := allowed
				allowed = func(_ Person, r Route, at where) error {
					if at.ns == "alpha" && r.Right == people.RightSee {
						return Problem{404, "not yours"}
					}
					return nil
				}
				t.Cleanup(func() { allowed = was })
				if res := ask(s, "GET", "/api/jobs", ""); strings.TrimSpace(res.Body.String()) != "[]" {
					t.Errorf("listed: %s", res.Body)
				}
			}
			calls()
			// The words of an unknown Job, whatever is the reason.
			if res := post(s, c.path, cancel); res.Code != c.status || res.Body.String() != noJob(jobID).Error()+"\n" {
				t.Errorf("cancel: %d %s", res.Code, res.Body)
			}
			if c.path == "alpha" && read(s) != c.status {
				t.Errorf("log: %d", read(s))
			}
			if made := calls(); strings.Contains(made, " patch job ") || strings.Contains(made, " exec ") || strings.Contains(made, " logs ") {
				t.Errorf("calls:\n%s", made)
			}
		})
	}
}

func mustRead(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// Catches: an id that reaches kubectl as an option or a path.
func TestIdsAreChecked(t *testing.T) {
	s, calls, _ := withJobs(t)
	for _, id := range []string{"-n", "..%2Fx", "x", "d0123456789-10%20-A"} {
		calls()
		read, cancel := ask(s, "GET", "/api/jobs/"+id, ""), post(s, "alpha", `{"action":"cancel","job":"`+strings.ReplaceAll(id, "%2F", "/")+`"}`)
		if made := calls(); read.Code != 404 || cancel.Code != 404 || strings.Contains(made, " job ") {
			t.Errorf("%s: %d %d\n%s", id, read.Code, cancel.Code, made)
		}
	}
}

// Catches: a list without who started, why a Job waits, who cancelled or why a removal failed; a Job that waits and
// counts itself or those behind it; -10 listed before -9; a time that hides the record of the deploy behind its Job; and
// the log of an older Job given as that of the last deploy.
func TestTheServerListsItsJobs(t *testing.T) {
	s, _, put := withJobs(t)
	waits := `,"spec":{"suspend":true}`
	failed := `,"status":{"conditions":[{"type":"Failed","status":"True"}]}`
	// What the removal wrote where Kubernetes reads why a container ended.
	put("pods", strings.Replace(string(mustRead(t, "pods")), `{"items":[`, `{"items":[{"metadata":{"name":"gone","labels":{"job-name":"d0123456789-8"}},
		"status":{"containerStatuses":[{"name":"deploy","state":{"terminated":{"exitCode":1,"message":"kubectl delete failed"}}}]}},`, 1))
	removal := strings.Replace(aJob("d0123456789-8", "1234abcd-0000", failed), `"ploceus.dev/kind":"deploy"`, `"ploceus.dev/kind":"destroy"`, 1)
	cancelled := strings.Replace(aJob("d0123456789-9", "1234abcd-0000", ""), `"ploceus.dev/by":"alice"`, `"ploceus.dev/by":"alice","ploceus.dev/cancelled-by":"bea"`, 1)
	put("jobs", `{"items":[`+aJob(jobID, "1234abcd-0000", waits)+","+aJob("d0123456789-11", "1234abcd-0000", waits)+","+cancelled+","+removal+`]}`)
	res := ask(s, "GET", "/api/jobs", "")
	var list []Job
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || len(list) != 4 {
		t.Fatalf("%v %s", err, res.Body)
	}
	for i, want := range []Job{
		{ID: "d0123456789-8", Kind: "destroy", Failed: true, Reason: "kubectl delete failed"},
		{ID: "d0123456789-9", Kind: "deploy", Running: true, Began: true, Cancelled: true, CancelledBy: "bea"},
		{ID: jobID, Kind: "deploy", Running: true, Began: true, Waiting: "waits for 1 other deploy"},
		{ID: "d0123456789-11", Kind: "deploy", Running: true, Began: true, Waiting: "waits for 2 other deploys"},
	} {
		want.Repo, want.NS, want.By, want.Started = "shop", "alpha", "alice", "2030-01-01T10:00:00Z"
		if list[i] != want {
			t.Errorf("%d: got %+v\nwant %+v", i, list[i], want)
		}
	}
	put("fetch", "of the newest\n")
	put("pods", `{"items":[{"metadata":{"name":"shop-pod","labels":{"job-name":"d0123456789-11"}},"status":{"initContainerStatuses":[{"name":"fetch","state":{"terminated":{}}}]}}]}`)
	put("build", "")
	put("job", aJob("d0123456789-11", "1234abcd-0000", ""))
	s.recent.drop()
	// Catches too: the log of the last Job given for a later deploy from a laptop, for one whose Job is gone, or for one of
	// another environment that somebody wrote in the entry.
	for name, c := range map[string]struct{ job, uid, log string }{
		"on record":              {"d0123456789-11", "1234abcd-0000", "of the newest\n"},
		"from a laptop":          {"", "1234abcd-0000", ""},
		"of a Job that is gone":  {"d0123456789-7", "1234abcd-0000", ""},
		"of the one before":      {"d0123456789-11", "0000ffff-0000", ""},
		"of another environment": {"d0123456789-11", "5678abcd-0000", ""},
	} {
		job := aJob("d0123456789-11", c.uid, "")
		if strings.HasPrefix(c.uid, "5678") {
			job = strings.Replace(job, `environment":"alpha"`, `environment":"beta"`, 1)
		}
		put("job", job)
		put("entries", `{"data":{"shop":"{\"job\":\"`+c.job+`\"}"}}`)
		s.recent.drop()
		var got struct{ Output string }
		res := ask(s, "GET", "/api/environments/alpha/deploylog/shop", "")
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || res.Code != 200 || got.Output != c.log {
			t.Errorf("%s: %d %s", name, res.Code, res.Body)
		}
	}
}

// Catches: a cancel that comes too late answered as a failure of the server, and a server without the images of its Jobs
// that answers the page with an error, or looks for Jobs that it can't have.
func TestWhatTheServerSaysWithoutAJobToEnd(t *testing.T) {
	s, calls, put := withJobs(t)
	put("job", aJob(jobID, "1234abcd-0000", `,"status":{"conditions":[{"type":"Complete","status":"True"}]}`))
	if res := post(s, "alpha", `{"action":"cancel","job":"`+jobID+`"}`); res.Code != 409 || !strings.Contains(res.Body.String(), "it already ended") {
		t.Errorf("%d %s", res.Code, res.Body)
	}
	t.Setenv("PLOCEUS_JOB_IMAGE", "")
	s.recent.drop()
	calls()
	list, log := ask(s, "GET", "/api/jobs", ""), ask(s, "GET", "/api/environments/alpha/deploylog/shop", "")
	if made := calls(); strings.TrimSpace(list.Body.String()) != "[]" || log.Code != 200 || strings.Contains(made, " job") {
		t.Errorf("%s %d %s\n%s", list.Body, log.Code, log.Body, made)
	}
}

// Catches: a kubectl for everybody who follows the same log, a removed right that the answer to another one gets around,
// and a Job deleted meanwhile answered as a failure of the server.
func TestFollowingALogAsksTheClusterOnce(t *testing.T) {
	s, calls, put := withJobs(t)
	s.recent.kept = time.Minute // a slow machine must not let an answer expire halfway
	put("build", "built\n")
	put("entries", `{"data":{"shop":"{\"job\":\"`+jobID+`\"}"}}`)
	read := func() (int, int) {
		return ask(s, "GET", "/api/jobs/"+jobID, "").Code, ask(s, "GET", "/api/environments/alpha/deploylog/shop", "").Code
	}
	if log, deploy := read(); log != 200 || deploy != 200 {
		t.Fatal(log, deploy)
	}
	calls()
	for range 10 {
		read()
	}
	if made := calls(); made != "" {
		t.Errorf("asked again:\n%s", made)
	}
	was := allowed
	t.Cleanup(func() { allowed = was })
	allowed = func(Person, Route, where) error { return Problem{403, "not yours"} }
	if log, _ := read(); log != 403 {
		t.Errorf("refused: %d", log)
	}
	allowed = was
	// The Job is there when it is looked up and gone when its log is read.
	s.recent.drop()
	put("going", "")
	if res := ask(s, "GET", "/api/environments/alpha/deploylog/shop", ""); res.Code != 200 {
		t.Errorf("deleted meanwhile: %d %s", res.Code, res.Body)
	}
}

// Catches: a cancel of a later Job that got the name of the one the page shows, and a page that is not told the UID of
// the Jobs it lists and so can't say which one it means.
func TestACancelNamesTheJobThePageSees(t *testing.T) {
	s, calls, put := withJobs(t)
	put("job", withUID(aJob(jobID, "1234abcd-0000", ""), "ffff-0000"))
	put("jobs", `{"items":[`+withUID(aJob(jobID, "1234abcd-0000", ""), "ffff-0000")+`]}`)
	s.recent.drop()
	var list []Job
	if res := ask(s, "GET", "/api/jobs", ""); res.Code != 200 {
		t.Fatalf("%d %s", res.Code, res.Body)
	} else if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || len(list) != 1 || list[0].UID != "ffff-0000" {
		t.Fatalf("%v %s", err, res.Body)
	}
	// The page of a Job that is gone, holding its UID: the later one of that name is left alone.
	calls()
	if res := post(s, "alpha", `{"action":"cancel","job":"`+jobID+`","uid":"eeee-0000"}`); res.Code != 409 ||
		!strings.Contains(res.Body.String(), "it already ended") {
		t.Errorf("the one before: %d %s", res.Code, res.Body)
	}
	if made := calls(); strings.Contains(made, "patch job") {
		t.Errorf("asked the cluster:\n%s", made)
	}
	for _, uid := range []string{"ffff-0000", ""} { // the one that is meant, and a page that says nothing
		s.recent.drop()
		if res := post(s, "alpha", `{"action":"cancel","job":"`+jobID+`","uid":"`+uid+`"}`); res.Code != 200 {
			t.Errorf("with %q: %d %s", uid, res.Code, res.Body)
		}
		if made := calls(); !strings.Contains(made, "patch job") {
			t.Errorf("with %q, calls:\n%s", uid, made)
		}
	}
}

// withUID gives a Job the UID of its own, which is what a page sends back with a cancel.
func withUID(job, uid string) string {
	return strings.Replace(job, `"name":"`+jobID+`"`, `"name":"`+jobID+`","uid":"`+uid+`"`, 1)
}

// Catches: a record that names somebody else than who cancelled, or says that nobody checked who signed in.
func TestTheCancelCarriesTheNameOfWhoAsked(t *testing.T) {
	s, calls, _ := withJobs(t)
	calls()
	if res := post(s, "alpha", `{"action":"cancel","job":"`+jobID+`"}`); res.Code != 200 {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	if made := calls(); !strings.Contains(made, `"ploceus.dev/cancelled-by":"bea"`) || !strings.Contains(made, `"ploceus.dev/cancelled-by-checked":`) {
		t.Errorf("calls:\n%s", made)
	}
}
