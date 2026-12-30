package api

// Redeploy: a clean-up that notes what to deploy again, and opening that starts it.

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
	"github.com/vbrhino/ploceus/internal/people"
)

const (
	shopAt = "https://git.example/team/shop"
	blogAt = "https://git.example/team/blog"
)

type redeploying struct {
	t   *testing.T
	s   *Service
	c   *kubetest.Cluster
	log *notes
}

// toRedeploy is a server with alpha of owner in blue, and a catalog with shop, blog and one of team green.
func toRedeploy(t *testing.T) *redeploying {
	t.Helper()
	r := &redeploying{t: t, c: kubetest.Fake(t), log: &notes{}}
	t.Setenv("PLOCEUS_JOB_IMAGE", "platform")
	t.Setenv("PLOCEUS_BUILDCTL_IMAGE", "buildkit")
	r.c.Environment("alpha", time.Hour, map[string]string{"last": kube.Now()})
	r.c.Change("alpha", "", func(o *kubetest.Object) {
		o.Labels[kube.PersonLabel], o.Labels[kube.TeamLabel], o.Labels[kube.OwnerLabel] = keys["owner"], "blue", "owner"
	})
	r.catalog(map[string]string{"shop": repoEntry(shopAt, "blue"), "blog": repoEntry(blogAt, "blue"), "theirs": repoEntry("https://git.example/green/theirs", "green")})
	s, _ := populated()
	s.Audit = r.log
	// As the server reads them, under the lock too.
	var stored struct {
		Items []struct {
			Data     map[string]string
			Metadata struct {
				Name   string
				Labels map[string]string
			}
		}
	}
	if err := json.Unmarshal([]byte(storedAs(t, everybody())), &stored); err != nil {
		t.Fatal(err)
	}
	for _, o := range stored.Items {
		r.c.Put("ploceus-people", o.Metadata.Name, o.Data)
		r.c.Change("ploceus-people", o.Metadata.Name, func(kept *kubetest.Object) { kept.Labels = o.Metadata.Labels })
	}
	s.People = &people.Cache{}
	r.s = s
	return r
}

func repoEntry(address, team string) string {
	return "{repository: " + address + ", branch: main, teams: [" + team + "]}"
}

func (r *redeploying) catalog(data map[string]string) {
	r.c.Put("ploceus-system", "ploceus-catalog", data)
}

func (r *redeploying) ask(role, body string) *httptest.ResponseRecorder {
	return as(r.s, role, "POST", "/api/environments/alpha", body)
}

const both = `[{"repo":"shop","ref":"main","repository":"` + shopAt + `"},{"repo":"blog","ref":"v2"}]`

func (r *redeploying) clean(list string) *httptest.ResponseRecorder {
	return r.ask("owner", `{"action":"clean","confirm":"alpha","deploy":`+list+`}`)
}

// cleaned is the loop as far as this is concerned: the records are new and the environment can be opened.
func (r *redeploying) cleaned() {
	r.c.Put("alpha", kube.ReposState, map[string]string{})
	r.c.Change("alpha", "", func(o *kubetest.Object) { o.Labels[kube.ClosedLabel] = kube.Clean })
}

// stopped is after a Redeploy that got as far as a clean environment.
func stopped(t *testing.T) *redeploying {
	t.Helper()
	r := toRedeploy(t)
	if res := r.clean(both); res.Code != 200 {
		t.Fatal(res.Code, res.Body)
	}
	r.cleaned()
	return r
}

func (r *redeploying) open() *httptest.ResponseRecorder {
	return r.ask("owner", `{"action":"open","deploy":true}`)
}

func (r *redeploying) note() (string, bool) {
	text, there := r.c.Namespace("alpha").Annotations[kube.RedeployNote]
	return text, there
}

// jobs are the repositories that a Job was started for, as the audit log has them, and who asked.
func (r *redeploying) jobs() (started []string) {
	r.log.mu.Lock()
	defer r.log.mu.Unlock()
	for _, e := range r.log.entries {
		if e.Action == "deploy" && e.Outcome == "done" {
			started = append(started, e.What+" "+e.Detail+" "+e.Who)
		}
	}
	slices.Sort(started)
	return started
}

// Catches: a list that isn't kept, or goes with the label, an address other than that of the catalog, a repository that
// isn't deployed once it is open, one under the name of who cleaned up, and a log without the names.
func TestRedeployDeploysAgainOnceItIsOpen(t *testing.T) {
	r := toRedeploy(t)
	res := r.clean(both)
	if res.Code != 200 || !strings.Contains(res.Body.String(), `"noted":true`) {
		t.Fatal(res.Code, res.Body)
	}
	if note, _ := r.note(); note != "shop main "+shopAt+"\nblog v2 "+blogAt {
		t.Fatalf("%q", note)
	}
	if body := as(r.s, "owner", "GET", "/api/environments", "").Body.String(); !strings.Contains(body, `"redeploy":["shop","blog"]`) {
		t.Error(body)
	}
	r.cleaned()
	res = r.ask("admin", `{"action":"open","deploy":true}`)
	if _, there := r.note(); res.Code != 200 || there || r.c.Namespace("alpha").Labels[kube.ClosedLabel] != "" {
		t.Errorf("%d %s", res.Code, res.Body)
	}
	if got := r.jobs(); !slices.Equal(got, []string{"blog v2 admin", "shop main admin"}) {
		t.Error(got)
	}
	if entries := r.c.ConfigMap("alpha", kube.DeploysState); entries == nil || entries.Data["shop"] == "" || entries.Data["blog"] == "" {
		t.Errorf("%+v", entries)
	}
	if first := r.log.entries[0]; first.Action != "clean" || first.What != "shop, blog" {
		t.Errorf("%+v", first)
	}
	// Under the name of who went on, not of who cleaned up.
	var by []string
	for _, e := range r.log.entries {
		if e.Action == "deploy" {
			by = append(by, e.Who+" "+e.What+" "+e.Detail)
		}
	}
	slices.Sort(by)
	if !slices.Equal(by, []string{"admin blog v2", "admin shop main"}) {
		t.Error(by)
	}
}

// Catches: a Job that no request of a person asked for: after an opening without deploy, of a new owner, or of one that
// is open already.
func TestAnOpeningThatDoesNotDeployTakesTheNoteAway(t *testing.T) {
	for name, c := range map[string]struct {
		role, body string
		prepare    func(*redeploying)
	}{
		"without deploy": {"owner", `{"action":"open"}`, func(*redeploying) {}},
		"taken over": {"admin", `{"action":"open","deploy":true}`, func(r *redeploying) {
			r.c.Change("alpha", "", func(o *kubetest.Object) { o.Labels[kube.PersonLabel] = keys["blocked"] })
		}},
		"open already": {"owner", `{"action":"open"}`, func(r *redeploying) {
			r.c.Change("alpha", "", func(o *kubetest.Object) { delete(o.Labels, kube.ClosedLabel) })
		}},
	} {
		r := stopped(t)
		c.prepare(r)
		res := r.ask(c.role, c.body)
		if _, there := r.note(); res.Code != 200 || there || len(r.jobs()) != 0 {
			t.Errorf("%s: %d %s %v %v", name, res.Code, res.Body, there, r.jobs())
		}
	}
}

// Catches: a noted commit deployed over a repository that was deployed by hand since the clean-up.
func TestARecordSinceTheCleanUpIsntDeployedOver(t *testing.T) {
	r := stopped(t)
	r.c.Put("alpha", kube.ReposState, map[string]string{"shop": `{"commit":"newer","ref":"main","at":"2026-01-01T00:00:00Z"}`})
	res := r.open()
	note, there := r.note()
	why := "shop isn't deployed again: it was deployed here meanwhile"
	if got := r.jobs(); res.Code != 200 || !strings.Contains(res.Body.String(), why) ||
		!strings.Contains(res.Body.String(), `"notDeployed":["`+why+`"]`) || there || note != "" || !slices.Equal(got, []string{"blog v2 owner"}) {
		t.Errorf("%d %s %q %v", res.Code, res.Body, note, got)
	}
}

// Catches: a failed attempt in the record of attempts taken for a deploy since the clean-up.
func TestAFailedAttemptIsntADeploySinceTheCleanUp(t *testing.T) {
	r := stopped(t)
	r.c.Put("alpha", kube.ReposState, map[string]string{"blog": `{"commit":"newer","ref":"v2","at":"2026-01-01T00:00:00Z"}`})
	r.c.Put("alpha", kube.DeploysState, map[string]string{"shop": `{"id":"old","commit":"bad","ref":"main","started":"2026-01-01T00:00:00Z",` +
		`"seen":"2026-01-01T00:00:00Z","ended":"2026-01-01T00:00:01Z","reason":"failed"}`})
	res := r.open()
	if got := r.jobs(); res.Code != 200 || !slices.Equal(got, []string{"shop main owner"}) ||
		!strings.Contains(res.Body.String(), "blog isn't deployed again: it was deployed here meanwhile") {
		t.Errorf("%d %s %v", res.Code, res.Body, got)
	}
}

// Catches: an unreadable record deploying anyway, or a line lost because the read failed.
func TestAnUnreadableRecordDeploysNothingAndKeepsTheLine(t *testing.T) {
	const shopOnly = `[{"repo":"shop","ref":"main","repository":"` + shopAt + `"}]`
	for name, c := range map[string]struct {
		list           string
		makeUnreadable func(*redeploying)
		note           string
	}{
		"broken record": {both, func(r *redeploying) { r.c.Put("alpha", kube.ReposState, map[string]string{"shop": "not a record"}) },
			"shop main " + shopAt + "\nblog v2 " + blogAt},
		"read fails": {shopOnly, func(r *redeploying) {
			var mu sync.Mutex
			failed := false
			r.c.Before(func(args string) string {
				if !strings.Contains(args, "get -o json configmap "+kube.ReposState) {
					return ""
				}
				mu.Lock()
				defer mu.Unlock()
				if failed {
					return ""
				}
				failed = true
				return "error: the server is away"
			})
		}, "shop main " + shopAt},
	} {
		r := toRedeploy(t)
		if res := r.clean(c.list); res.Code != 200 {
			t.Fatal(name, res.Code, res.Body)
		}
		r.cleaned()
		c.makeUnreadable(r)
		res := r.open()
		note, there := r.note()
		if got := r.jobs(); res.Code != 200 || len(got) != 0 || !there || note != c.note ||
			!strings.Contains(res.Body.String(), `"notDeployed":["shop isn't deployed yet, go on later:`) {
			t.Errorf("%s: %d %s %q %v", name, res.Code, res.Body, note, got)
		}
	}
}

// Catches: a second clean-up that puts its list on one that runs.
func TestTheFirstListCounts(t *testing.T) {
	r := toRedeploy(t)
	r.clean(`[{"repo":"shop","ref":"main"}]`)
	before := len(r.c.Writes())
	res := r.clean(`[{"repo":"blog","ref":"main"}]`)
	note, _ := r.note()
	if res.Code != 200 || !strings.Contains(res.Body.String(), "stays as the first clean-up said it") || strings.Contains(res.Body.String(), "noted") ||
		note != "shop main "+shopAt || slices.ContainsFunc(r.c.Writes()[before:], func(w string) bool { return strings.Contains(w, "patch namespace") }) {
		t.Errorf("%d %s %q", res.Code, res.Body, note)
	}
}

// Catches: a list of an earlier request that is deployed after one that has none.
func TestACleanUpWithoutAListDropsTheEarlierOne(t *testing.T) {
	for _, at := range []string{kube.Cleaning, kube.Settling, kube.Clean} {
		r := toRedeploy(t)
		r.clean(both)
		r.c.Change("alpha", "", func(o *kubetest.Object) { o.Labels[kube.ClosedLabel] = at })
		res := r.clean(`[]`)
		if _, there := r.note(); res.Code != 200 || there || !strings.Contains(res.Body.String(), "this request has no list") {
			t.Errorf("%s: %d %s", at, res.Code, res.Body)
		}
		r.cleaned()
		if res = r.ask("owner", `{"action":"open","deploy":true}`); res.Code != 200 || len(r.jobs()) != 0 {
			t.Errorf("%s: %d %s %v", at, res.Code, res.Body, r.jobs())
		}
	}
}

// Catches: a list with one bad item that stops the environment all the same.
func TestABadListStopsNothing(t *testing.T) {
	var many []string
	for i := range mostAgain + 1 {
		many = append(many, `{"repo":"r`+strconv.Itoa(i)+`","ref":"main"}`)
	}
	for name, c := range map[string]struct {
		list, said string
		code       int
	}{
		"name":         {`[{"repo":"-x","ref":"main"}]`, "invalid repository name", 400},
		"twice":        {`[{"repo":"shop","ref":"main"},{"repo":"shop","ref":"main"}]`, "twice", 400},
		"ref":          {`[{"repo":"shop","ref":"--upload-pack=x"}]`, "shop: a branch or commit", 400},
		"51":           {"[" + strings.Join(many, ",") + "]", "at most 50", 400},
		"address":      {`[{"repo":"shop","ref":"main","repository":"https://git.example/other/shop"}]`, "is another repository now", 409},
		"another team": {`[{"repo":"shop","ref":"main"},{"repo":"theirs","ref":"main"}]`, `not in the catalog`, 409},
	} {
		r := toRedeploy(t)
		res := r.clean(c.list)
		if res.Code != c.code || !strings.Contains(res.Body.String(), c.said) || r.c.Namespace("alpha").Labels[kube.ClosedLabel] != "" {
			t.Errorf("%s: %d %s", name, res.Code, res.Body)
		}
	}
}

// Catches: a catalog that can't be read keeping somebody from stopping an environment.
func TestAnEmptyListNeedsNoCatalog(t *testing.T) {
	r := toRedeploy(t)
	r.c.Before(func(args string) string {
		if strings.Contains(args, "ploceus-catalog") {
			return "error: the server is away"
		}
		return ""
	})
	if res := r.clean(`[{"repo":"shop","ref":"main"}]`); res.Code == 200 {
		t.Error(res.Code, res.Body)
	}
	if res := r.clean(`[]`); res.Code != 200 || r.c.Namespace("alpha").Labels[kube.ClosedLabel] != kube.Cleaning {
		t.Error(res.Code, res.Body)
	}
}

// Catches: an opening that stopped after some write and doesn't get every repository deployed, or deploys one twice.
func TestGoingOnAfterAnOpeningStoppedAnywhere(t *testing.T) {
	for n := 1; ; n++ {
		r := stopped(t)
		var mu sync.Mutex
		writes := 0
		r.c.Before(func(args string) string {
			mu.Lock()
			defer mu.Unlock()
			if strings.Contains(args, "get -o json") || strings.Contains(args, "--dry-run") {
				return ""
			}
			if writes++; writes == n {
				return "error: the server is away"
			}
			return ""
		})
		r.open()
		if writes < n {
			if n < 5 {
				t.Fatal("only", writes, "writes")
			}
			return
		}
		r.c.Before(nil)
		res := r.open()
		// A claim of a Job that was never made refuses like one that runs: the line goes, and the deploy shows it.
		entries := r.c.ConfigMap("alpha", kube.DeploysState)
		_, there := r.note()
		if res.Code != 200 || there || entries == nil || entries.Data["shop"] == "" || entries.Data["blog"] == "" {
			t.Errorf("write %d: %d %s %v %+v", n, res.Code, res.Body, there, entries)
		}
		if got := r.jobs(); len(slices.Compact(got)) != len(got) {
			t.Errorf("write %d: %v", n, got)
		}
	}
}

// Catches: a second Job when two go on at once.
func TestTwoWhoGoOnAtOnce(t *testing.T) {
	r := stopped(t)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { r.open() })
	}
	wg.Wait()
	if got := r.jobs(); len(got) != 2 {
		t.Error(got)
	}
}

// atTheFirstJob does something once, when the first Job is about to be made.
func (r *redeploying) atTheFirstJob(do func()) {
	var once sync.Once
	r.c.Before(func(args string) string {
		if strings.Contains(args, "ploceus-deploys") && strings.HasPrefix(args, "-n alpha patch") {
			once.Do(do)
		}
		return ""
	})
}

// Catches: deploys that go on in an environment that was closed or given meanwhile, or for who lost the right.
func TestGoingOnStops(t *testing.T) {
	for name, do := range map[string]func(*redeploying){
		"closed again": func(r *redeploying) {
			r.c.Change("alpha", "", func(o *kubetest.Object) { o.Labels[kube.ClosedLabel] = kube.Cleaning })
		},
		"the note is gone": func(r *redeploying) {
			r.c.Change("alpha", "", func(o *kubetest.Object) { delete(o.Annotations, kube.RedeployNote) })
		},
		"blocked": func(r *redeploying) {
			r.c.Change("ploceus-people", "person-"+keys["owner"], func(o *kubetest.Object) { o.Data["state"] = people.Blocked })
		},
	} {
		r := stopped(t)
		r.atTheFirstJob(func() { do(r) })
		r.open()
		// Not even asked for: the one that was under way is the last.
		asked := slices.DeleteFunc(slices.Clone(r.log.entries), func(e audit.Entry) bool { return e.Action != "deploy" })
		if len(asked) != 1 {
			t.Errorf("%s: %+v", name, asked)
		}
		// The note of a new clean-up is not this one's to change.
		if note, _ := r.note(); name == "closed again" && !strings.Contains(note, "blog") {
			t.Errorf("%s: %q", name, note)
		}
	}
}

// Catches: one that is refused and keeps the others back or stays noted for ever, and a Job from an address that changed.
func TestARefusedRepositoryIsNamedAndTheOthersGoOn(t *testing.T) {
	for name, c := range map[string]struct{ shop, said string }{
		"another address":  {repoEntry("https://git.example/other/shop", "blue"), "shop isn't deployed again: shop is another repository now"},
		"left the catalog": {"", "is not in the catalog"},
	} {
		r := stopped(t)
		data := map[string]string{"blog": repoEntry(blogAt, "blue")}
		if c.shop != "" {
			data["shop"] = c.shop
		}
		r.catalog(data)
		res := r.open()
		_, there := r.note()
		if got := r.jobs(); res.Code != 200 || !strings.Contains(res.Body.String(), c.said) || !strings.Contains(res.Body.String(), `"notDeployed":["`) || there || !slices.Equal(got, []string{"blog v2 owner"}) {
			t.Errorf("%s: %d %s %v %v", name, res.Code, res.Body, there, got)
		}
	}
}

// Catches: a line taken off after a failure that may pass, and one failure that holds up the others.
func TestWhatFailedStaysForLater(t *testing.T) {
	r := stopped(t)
	// There already, so that only the write of one repository fails.
	r.c.Put("alpha", kube.DeploysState, map[string]string{})
	r.c.Before(func(args string) string {
		if strings.HasPrefix(args, "-n alpha patch configmap "+kube.DeploysState) && !strings.Contains(args, "blog") {
			return "error: the server is away"
		}
		return ""
	})
	res := r.open()
	note, _ := r.note()
	if res.Code != 200 || !strings.Contains(res.Body.String(), `"notDeployed":["shop isn't deployed yet, go on later:`) || note != "shop main "+shopAt {
		t.Errorf("%d %s %q", res.Code, res.Body, note)
	}
	if got := r.jobs(); !slices.Equal(got, []string{"blog v2 owner"}) {
		t.Error(got)
	}
}

// Catches: a Job without an entry in the audit log.
func TestWithoutALogNoJob(t *testing.T) {
	r := stopped(t)
	r.c.Before(func(args string) string {
		if strings.HasPrefix(args, "patch namespace") { // the opening itself
			r.log.mu.Lock()
			defer r.log.mu.Unlock()
			r.log.broken = errors.New("full")
		}
		return ""
	})
	res := r.open()
	note, _ := r.note()
	if !strings.Contains(res.Body.String(), "audit log can't be written") || !strings.Contains(note, "shop") || r.c.ConfigMap("alpha", kube.DeploysState) != nil {
		t.Errorf("%d %s %q", res.Code, res.Body, note)
	}
}
