package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/people"
)

// infraJob is a Job of the shared infra that runs.
const infraJob = `{"metadata":{"name":"` + jobID + `","uid":"u1","resourceVersion":"1","labels":{"ploceus.dev/deploy":"d0123456789"},
	"annotations":{"ploceus.dev/kind":"shared","ploceus.dev/ref":"1.4.0","ploceus.dev/by":"alice"}}}`

// installing is a world in which that Job runs, or nothing when there is none; its log works.
func installing(t *testing.T, there bool) (s *Service, log *notes, calls func() string) {
	t.Helper()
	calls = world(t, `*"get -o json configmap ploceus-shared"*) echo '{"data":{"version":"1.3.0","components":"{\"mocks\":[\"mocks\"],\"jaeger\":[\"jaeger\"]}"}}';;`)
	put(t, "job", map[bool]string{true: infraJob}[there])
	s, log = populated()
	log.broken = nil
	return s, log, calls
}

func infraAsk(s *Service, role, path, body string) *httptest.ResponseRecorder {
	s.recent.drop()
	method := "GET"
	if body != "" {
		method = "POST"
	}
	return as(s, role, method, path, body)
}

// Catches: the install of the shared infra listed, followed or cancelled by who isn't a global admin, told to them as
// something else than a Job that isn't there, or cancelled through an environment.
func TestOnlyAGlobalAdminHasTheSharedInfra(t *testing.T) {
	s, _, calls := installing(t, true)
	gone := noJob(jobID).Error() + "\n"
	cancel := `{"action":"cancel","job":"` + jobID + `"}`
	for _, role := range roles {
		if role == "global" {
			continue
		}
		list, read := infraAsk(s, role, "/api/jobs", ""), infraAsk(s, role, "/api/jobs/"+jobID, "")
		calls()
		install := infraAsk(s, role, "/api/shared", `{"action":"install"}`)
		stop, shown := infraAsk(s, role, "/api/shared", cancel), infraAsk(s, role, "/api/shared", "")
		if made := calls(); strings.Contains(made, "create -f -") || strings.Contains(made, " patch job ") {
			t.Errorf("%s:\n%s", role, made)
		}
		if strings.Contains(list.Body.String(), jobID) {
			t.Errorf("%s lists %s", role, list.Body)
		}
		if role != "blocked" && (read.Code != 404 || read.Body.String() != gone) {
			t.Errorf("%s reads %d %s", role, read.Code, read.Body)
		}
		for _, res := range []*httptest.ResponseRecorder{install, stop, shown} {
			if res.Code != 403 || role != "blocked" && res.Body.String() != people.OnlyAdmins+"\n" {
				t.Errorf("%s: %d %s", role, res.Code, res.Body)
			}
		}
	}
	// Not even who may change an environment reaches it by naming one.
	if res := infraAsk(s, "owner", "/api/environments/alpha", cancel); res.Code != 404 || res.Body.String() != gone {
		t.Errorf("through alpha: %d %s", res.Code, res.Body)
	}
	if res := infraAsk(s, "global", "/api/jobs", ""); !strings.Contains(res.Body.String(), `"kind":"shared"`) {
		t.Errorf("%d %s", res.Code, res.Body)
	}
	if res := infraAsk(s, "global", "/api/jobs/"+jobID, ""); res.Code != 200 {
		t.Errorf("%d %s", res.Code, res.Body)
	}
	var infra SharedInfra
	res := infraAsk(s, "global", "/api/shared", "")
	if err := json.Unmarshal(res.Body.Bytes(), &infra); err != nil || infra.Version != "1.3.0" || strings.Join(infra.Components, " ") != "jaeger mocks" {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: a cancel that leaves the Job as it was, an entry without who and which version, one in the log of a team, and
// the Job of an environment cancelled as if it were the shared infra.
func TestACancelOfTheSharedInfra(t *testing.T) {
	s, log, calls := installing(t, true)
	cancel := `{"action":"cancel","job":"` + jobID + `"}`
	calls()
	res := infraAsk(s, "global", "/api/shared", cancel)
	if made := calls(); res.Code != 200 || res.Body.String() != "{}\n" || !strings.Contains(made, `"ploceus.dev/cancelled-by"`) {
		t.Fatalf("%d %s\n%s", res.Code, res.Body, made)
	}
	want := audit.Entry{Who: "global", ID: keys["global"], Checked: true, Action: "cancel", What: jobID, Detail: "shared infra 1.4.0", Outcome: "done"}
	if len(log.entries) != 1 || log.entries[0] != want {
		t.Errorf("%+v", log.entries)
	}
	res = infraAsk(s, "global", "/api/shared", `{"action":"cancel","job":"--all"}`)
	if made := calls(); res.Code != 404 || strings.Contains(made, "--all") {
		t.Errorf("no name of a Job: %d %s\n%s", res.Code, res.Body, made)
	}
	put(t, "job", aJob(jobID, "1234abcd-0000", ""))
	calls()
	res = infraAsk(s, "global", "/api/shared", cancel)
	if made := calls(); res.Code != 404 || res.Body.String() != noJob(jobID).Error()+"\n" || strings.Contains(made, " patch job ") {
		t.Errorf("of alpha: %d %s\n%s", res.Code, res.Body, made)
	}
}

// Catches: a cancel from a page that shows an install that is gone, which ends the later one of that name.
func TestACancelOfTheSharedInfraThatIsGone(t *testing.T) {
	s, _, calls := installing(t, true)
	for _, c := range []struct {
		uid     string
		code    int
		patched bool
	}{{"gone", 409, false}, {"u1", 200, true}} {
		calls()
		res := infraAsk(s, "global", "/api/shared", `{"action":"cancel","job":"`+jobID+`","uid":"`+c.uid+`"}`)
		if made := calls(); res.Code != c.code || strings.Contains(made, " patch job ") != c.patched {
			t.Errorf("%s: %d %s\n%s", c.uid, res.Code, res.Body, made)
		}
		if !c.patched && !strings.Contains(res.Body.String(), "it already ended") {
			t.Errorf("%s: %s", c.uid, res.Body)
		}
	}
}

// Catches: a version that is none handed on to Helm, another field that chooses the chart or its values, an entry
// without the version, a second install beside one that runs, and a server without its settings that makes a Job.
func TestAnInstallOfTheSharedInfra(t *testing.T) {
	s, log, calls := installing(t, false)
	for _, body := range []string{`"version":"-h"`, `"version":"1.4.0;x"`, `"version":"` + strings.Repeat("1", 101) + `"`,
		`"version":"1.4.0","chart":"oci://elsewhere/x"`, `"values":"a: b"`, `"namespace":"ploceus-system"`, `"version":14`} {
		calls()
		res := infraAsk(s, "global", "/api/shared", `{"action":"install",`+body+`}`)
		if made := calls(); res.Code != 400 || strings.Contains(made, "create -f -") || len(log.entries) != 0 {
			t.Errorf("%s: %d %s\n%s", body, res.Code, res.Body, made)
		}
	}
	calls()
	res := infraAsk(s, "global", "/api/shared", `{"action":"install","version":"1.4.0"}`)
	var started Started
	if made := calls(); res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &started) != nil || !jobName.MatchString(started.ID) || !strings.Contains(made, "create -f -") {
		t.Fatalf("%d %s\n%s", res.Code, res.Body, made)
	}
	want := audit.Entry{Who: "global", ID: keys["global"], Checked: true, Action: "install", What: "shared infra 1.4.0", Outcome: "done"}
	if len(log.entries) != 1 || log.entries[0] != want {
		t.Errorf("%+v", log.entries)
	}
	put(t, "job", strings.Replace(infraJob, "d0123456789-10", started.ID, 1))
	if res := infraAsk(s, "global", "/api/shared", `{"action":"install"}`); res.Code != 409 || !strings.Contains(res.Body.String(), "is being installed by alice") {
		t.Errorf("%d %s", res.Code, res.Body)
	}
	t.Setenv("PLOCEUS_JOB_IMAGE", "")
	calls()
	res = infraAsk(s, "global", "/api/shared", `{"action":"install"}`)
	if made := calls(); res.Code != 409 || !strings.Contains(res.Body.String(), "no settings for deploys") || strings.Contains(made, "create -f -") {
		t.Errorf("%d %s\n%s", res.Code, res.Body, made)
	}
}

// Catches: a laptop that starts a Job with the key of whoever runs it.
func TestALaptopInstallsNoSharedInfra(t *testing.T) {
	calls := cluster(t)
	s := &Service{Laptop: &laptop{}}
	for _, body := range []string{"", `{"action":"install"}`, `{"action":"cancel","job":"` + jobID + `"}`} {
		method := "GET"
		if body != "" {
			method = "POST"
		}
		if res := ask(s, method, "/api/shared", body); res.Code != onlyOnTheServer.Status || res.Body.String() != onlyOnTheServer.Text+"\n" {
			t.Errorf("%s: %d %s", body, res.Code, res.Body)
		}
	}
	if made := calls(); made != "" {
		t.Error(made)
	}
}

// Catches: an install for who stopped being a global admin while it waited for its turn.
func TestAnInstallAsksTheRightAgainAfterTheWait(t *testing.T) {
	s, log, calls := installing(t, false)
	var gone atomic.Bool // written before the slots are free, read after
	s.People = &people.Cache{Load: func() (people.Directory, error) {
		d := everybody()
		if gone.Load() {
			d.Admins = map[string]bool{keys["elsewhere"]: true} // another one, so that there still is an admin
		}
		return d, nil
	}}
	s.recent.kept = time.Hour
	var release []func()
	for range atOnce {
		free, err := s.recent.slot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		release = append(release, free)
	}
	was := allowed
	t.Cleanup(func() { allowed = was })
	passed, once := make(chan struct{}), sync.Once{}
	allowed = func(who Person, row Route, at where) error {
		defer once.Do(func() { close(passed) })
		return was(who, row, at)
	}
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- as(s, "global", "POST", "/api/shared", `{"action":"install"}`) }()
	<-passed
	gone.Store(true)
	_ = s.People.Decide(t.Context(), people.Decision{}, time.Now()) // whatever it says, the next question reads the people anew
	calls()
	for _, free := range release {
		free()
	}
	select {
	case res := <-done:
		if made := calls(); res.Code != 403 || len(log.entries) != 1 || log.entries[0].Outcome != "refused" || strings.Contains(made, "create -f -") {
			t.Errorf("%d %s, %+v, calls %s", res.Code, res.Body, log.entries, made)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("no answer")
	}
}
