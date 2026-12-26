package api

// What a change of rights writes into Kubernetes right away.

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/people"
)

// binding is a server whose cluster has these people and this alpha. What a change writes of the people makes them
// "after", and a patch of the Namespace makes alpha "alphaAfter". "nobindings" fails the list of bindings, "stuck" every
// write of one, "keeps" the removal of an account and "noapply" what a new environment is made of.
func binding(t *testing.T, d people.Directory, alpha string) (s *Service, calls func() string) {
	t.Helper()
	calls = world(t,
		`*"get -o json configmaps -l ploceus.dev/people"*) cat "$PLOCEUS_HOME/people";;`,
		`*"delete --raw /api/v1/namespaces/ploceus-people/serviceaccounts/"*) if [ -e "$PLOCEUS_HOME/keeps" ]; then echo 'error: the server is away' >&2; exit 1; fi;;`,
		`*"apply -f -"*) cat >/dev/null; if [ -e "$PLOCEUS_HOME/noapply" ]; then echo 'error: invalid manifest' >&2; exit 1; fi;;`,
		`*"-n ploceus-people patch configmap "*|*"-n ploceus-people create -f -"*|*"-n ploceus-people delete --raw"*) cat >/dev/null; if [ -e "$PLOCEUS_HOME/after" ]; then cp "$PLOCEUS_HOME/after" "$PLOCEUS_HOME/people"; fi;;`,
		`*"get -o json namespaces -l ploceus.dev/team=red"*) echo '{"items":[]}';;`,
		`*"get -o json rolebindings --all-namespaces"*) if [ -e "$PLOCEUS_HOME/nobindings" ]; then echo 'error: the server is away' >&2; exit 1; fi; cat "$PLOCEUS_HOME/bindings" 2>/dev/null || echo '{"items":[]}';;`,
		servers,
		`*"get -o json rolebinding ploceus-people"*) echo 'Error from server (NotFound): rolebindings not found' >&2; exit 1;;`,
		`*"patch namespace alpha"*) if [ -e "$PLOCEUS_HOME/once" ]; then if [ -e "$PLOCEUS_HOME/patched" ]; then echo 'error: the server is away' >&2; exit 1; fi; : > "$PLOCEUS_HOME/patched"; fi; cat "$PLOCEUS_HOME/alphaAfter" > "$PLOCEUS_HOME/alpha";;`,
		`*"create -f -"*|*"patch rolebinding "*|*"rolebindings/ploceus-people -f -"*) doc=$(cat); if [ -e "$PLOCEUS_HOME/stuck" ]; then echo 'error: the server is away' >&2; exit 1; fi; case "$doc" in *'"kind":"Namespace"'*|*'kind: Namespace'*) cat "$PLOCEUS_HOME/alphaAfter" > "$PLOCEUS_HOME/alpha";; *) printf '%s %s\n' "$*" "$doc" >> "$PLOCEUS_HOME/made";; esac;;`)
	put(t, "people", storedAs(t, d))
	put(t, "alpha", alpha)
	s, _ = populated()
	s.People = &people.Cache{}
	s.Audit = &notes{}
	return s, calls
}

// bindingOf is the list of bindings with that of alpha, of these.
func bindingOf(who ...string) string {
	var subjects []string
	for _, name := range who {
		subjects = append(subjects, `{"kind":"ServiceAccount","name":"person-`+keys[name]+`","namespace":"ploceus-people"}`)
	}
	return `{"items":[{"metadata":{"name":"ploceus-people","namespace":"alpha","uid":"u1","resourceVersion":"3"},` +
		`"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"admin"},"subjects":[` + strings.Join(subjects, ",") + `]}]}`
}

// madeBindings are the writes of bindings that the cluster got, as one text.
func madeBindings() string {
	raw, _ := os.ReadFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "made"))
	return string(raw)
}

// posted sends a request and fails when it doesn't end: a binding that is written under the lock of the people waits for
// itself.
func posted(t *testing.T, s *Service, role, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- as(s, role, "POST", path, body) }()
	select {
	case res := <-done:
		return res
	case <-time.After(30 * time.Second):
		t.Fatal(path, body, "doesn't end")
		return nil
	}
}

// numberOf is that of the account that this key is made of.
func numberOf(name string) string {
	return strconv.Itoa(100 + slices.Index(append([]string{"eve"}, roles...), name))
}

// changed is everybody after a change.
func changed(change func(people.Directory)) people.Directory {
	d := everybody()
	change(d)
	return d
}

// lead makes somebody an admin of team blue.
func lead(name string) func(people.Directory) {
	return func(d people.Directory) { d.Teams["blue"].Roles[keys[name]] = people.TeamAdmin }
}

func state(name, state string) func(people.Directory) {
	return func(d people.Directory) {
		p := d.People[keys[name]]
		p.State = state
		d.People[p.Key] = p
	}
}

// Catches: a change of who may change an environment that doesn't write the binding, or writes it on what was before
// the change. A new way to change a right that forgets it belongs here.
func TestEveryChangeOfARightWritesTheBindings(t *testing.T) {
	open := alphaNow(keys["owner"], "blue", keys["shared"])
	sharedWith := func(names ...string) string {
		var all []string
		for _, name := range names {
			all = append(all, keys[name])
		}
		return alphaNow(keys["owner"], "blue", strings.Join(all, ","))
	}
	const environment = "/api/environments/alpha"
	person := func(name string) string { return "/api/people/" + keys[name] }
	member := func(action, name string) string {
		return `{"action":"` + action + `","person":"` + keys[name] + `","login":"` + name + `"}`
	}
	// Who the binding of alpha has afterwards; nil when alpha loses its binding.
	all := []string{"admin", "global", "owner", "shared"}
	for name, c := range map[string]struct {
		before, after     func(people.Directory)
		alpha, alphaAfter string
		had               []string // the binding before
		role, path, body  string
		want              []string
	}{
		"share":   {alpha: open, alphaAfter: sharedWith("shared", "member"), had: all, role: "owner", path: environment, body: member("share", "member"), want: []string{"admin", "global", "member", "owner", "shared"}},
		"unshare": {alpha: open, alphaAfter: sharedWith(), had: all, role: "owner", path: environment, body: member("unshare", "shared"), want: []string{"admin", "global", "owner"}},
		"approve": {before: state("member", people.Waiting), after: state("member", people.Approved), alpha: sharedWith("member"), had: []string{"admin", "global", "owner"}, role: "global",
			path: person("member"), body: `{"action":"approve","login":"member"}`, want: []string{"admin", "global", "member", "owner"}},
		"add": {before: state("member", people.Waiting), after: state("member", people.Approved), alpha: sharedWith("member"), had: []string{"admin", "global", "owner"}, role: "global",
			path: "/api/people", body: `{"action":"add","login":"member","number":"` + numberOf("member") + `"}`, want: []string{"admin", "global", "member", "owner"}},
		"unblock": {alpha: open, had: all[1:], role: "global", path: person("blocked"), body: `{"action":"unblock","login":"blocked"}`,
			after: state("blocked", people.Approved), want: []string{"admin", "blocked", "global", "owner", "shared"}},
		"appoint": {after: func(d people.Directory) { d.Admins[keys["member"]] = true }, alpha: open, had: all, role: "global", path: person("member"),
			body: `{"action":"appoint","login":"member","confirm":"member"}`, want: []string{"admin", "global", "member", "owner", "shared"}},
		"dismiss": {before: func(d people.Directory) { d.Admins[keys["member"]] = true }, after: func(d people.Directory) { delete(d.Admins, keys["member"]) },
			alpha: open, had: []string{"admin", "global", "member", "owner", "shared"}, role: "global", path: person("member"),
			body: `{"action":"dismiss","login":"member","confirm":"member"}`, want: all},
		"block": {after: state("shared", people.Blocked), alpha: open, had: all, role: "global", path: person("shared"),
			body: `{"action":"block","login":"shared","confirm":"shared"}`, want: []string{"admin", "global", "owner"}},
		"team admin": {after: func(d people.Directory) { d.Teams["blue"].Roles[keys["member"]] = people.TeamAdmin }, alpha: open, had: all, role: "global",
			path: "/api/teams/blue", body: member("admin", "member"), want: []string{"admin", "global", "member", "owner", "shared"}},
		"admin to member": {before: lead("member"), after: func(d people.Directory) { lead("member")(d); d.Teams["blue"].Roles[keys["admin"]] = people.Member },
			alpha: open, had: []string{"admin", "global", "member", "owner", "shared"}, role: "global",
			path: "/api/teams/blue", body: member("member", "admin"), want: []string{"global", "member", "owner", "shared"}},
		"drop": {after: func(d people.Directory) { delete(d.Teams["blue"].Roles, keys["shared"]) }, alpha: open, had: all, role: "admin",
			path: "/api/teams/blue", body: member("drop", "shared"), want: []string{"admin", "global", "owner"}},
		"make a team": {after: func(d people.Directory) {
			d.Teams["red"] = people.Team{Roles: map[string]string{keys["member"]: people.TeamAdmin}}
			d.Teams["blue"].Roles[keys["member"]] = people.TeamAdmin // or nothing would show that the binding is looked at
		}, alpha: open, had: all, role: "global", path: "/api/teams/red", body: member("make", "member"), want: []string{"admin", "global", "member", "owner", "shared"}},
		"clean up": {alpha: closedAs("", keys["owner"]), alphaAfter: closedAs("cleaning", keys["owner"]), had: all, role: "owner", path: environment,
			body: `{"action":"clean","confirm":"alpha"}`},
		"give": {alpha: closedAs("", keys["owner"]), alphaAfter: closedAs("cleaning", keys["owner"]), had: all, role: "global", path: environment,
			body: member("give", "member")[:len(member("give", "member"))-1] + `,"team":"blue","confirm":"alpha"}`},
		"open": {alpha: closedAs("clean", keys["owner"]), alphaAfter: closedAs("", keys["owner"]), role: "owner", path: environment,
			body: `{"action":"open"}`, want: all},
		"create": {alphaAfter: open, role: "owner", path: environment, body: `{"action":"create","team":"blue"}`, want: all},
	} {
		t.Run(name, func(t *testing.T) {
			before := everybody()
			if c.before != nil {
				c.before(before)
			}
			s, calls := binding(t, before, c.alpha)
			if c.after != nil {
				d := changed(c.after)
				put(t, "after", storedAs(t, d))
			}
			put(t, "alphaAfter", c.alphaAfter)
			if c.had != nil {
				put(t, "bindings", bindingOf(c.had...))
			}
			res := posted(t, s, c.role, c.path, c.body)
			made := madeBindings()
			if res.Code != 200 {
				t.Fatalf("%d %s\n%s", res.Code, res.Body, calls())
			}
			if strings.Contains(res.Body.String(), "Kubernetes") {
				t.Errorf("all is written: %s", res.Body)
			}
			if c.want == nil {
				if !strings.Contains(made, "delete --raw") || !strings.Contains(made, `"uid":"u1"`) {
					t.Errorf("the binding stays: %q\n%s", made, calls())
				}
				return
			}
			var got []string
			for name, key := range keys {
				if strings.Contains(lastOfAlpha(made), "person-"+key) {
					got = append(got, name)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, c.want) {
				t.Errorf("%v, want %v: %q\n%s", got, c.want, made, calls())
			}
		})
	}
}

// lastOfAlpha is the last write of the binding of alpha.
func lastOfAlpha(made string) string {
	lines := strings.Split(made, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], "-n alpha ") {
			return lines[i]
		}
	}
	return ""
}

// Catches: a right that was taken away and still holds in Kubernetes without a word, a change that fails because of
// it, a line about an environment that they lost nothing of, and a warning after a gain.
func TestALossThatIsNotInKubernetesIsNamed(t *testing.T) {
	const environment = "/api/environments/alpha"
	open := alphaNow(keys["owner"], "blue", keys["shared"])
	all := []string{"admin", "global", "owner", "shared"}
	requests := map[string]struct {
		role, path, body, alphaAfter string
		after                        func(people.Directory)
		says                         string // empty: nothing about Kubernetes
	}{
		"unshare": {"owner", environment, `{"action":"unshare","person":"` + keys["shared"] + `","login":"shared"}`, alphaNow(keys["owner"], "blue", ""), nil,
			"Kubernetes still lets them change alpha: the server keeps trying to take that away"},
		"block": {"global", "/api/people/" + keys["shared"], `{"action":"block","login":"shared","confirm":"shared"}`, open, state("shared", people.Blocked),
			"They are still named in the binding of alpha: the server keeps trying to take that away"},
		"drop": {"admin", "/api/teams/blue", `{"action":"drop","person":"` + keys["shared"] + `","login":"shared"}`, open,
			func(d people.Directory) { delete(d.Teams["blue"].Roles, keys["shared"]) },
			"Kubernetes still lets them change alpha: the server keeps trying to take that away"},
		"clean up": {"owner", environment, `{"action":"clean","confirm":"alpha"}`, closedAs("cleaning", keys["owner"]), nil,
			"Kubernetes still lets people change it: the server keeps trying to take that away"},
		"give": {"global", environment, `{"action":"give","person":"` + keys["member"] + `","login":"member","team":"blue","confirm":"alpha"}`,
			closedAs("cleaning", keys["owner"]), nil, "Kubernetes still lets people change it: the server keeps trying to take that away"},
		"share": {"owner", environment, `{"action":"share","person":"` + keys["member"] + `","login":"member"}`,
			alphaNow(keys["owner"], "blue", keys["shared"]+","+keys["member"]), nil, ""},
	}
	for name, c := range requests {
		for _, broken := range []string{"stuck", "nobindings"} {
			t.Run(name+", "+broken, func(t *testing.T) {
				s, calls := binding(t, everybody(), open)
				if c.after != nil {
					put(t, "after", storedAs(t, changed(c.after)))
				}
				put(t, "alphaAfter", c.alphaAfter)
				put(t, "bindings", bindingOf(all...))
				put(t, broken, "x")
				res := posted(t, s, c.role, c.path, c.body)
				body := res.Body.String()
				if res.Code != 200 || c.says != "" && !strings.Contains(body, c.says) || c.says == "" && strings.Contains(body, "Kubernetes") {
					t.Errorf("%d %s\n%s", res.Code, body, calls())
				}
			})
		}
	}
	// Taking a share back from who may change it anyway loses nothing.
	s, _ := binding(t, everybody(), alphaNow(keys["owner"], "blue", keys["admin"]))
	put(t, "alphaAfter", alphaNow(keys["owner"], "blue", ""))
	put(t, "nobindings", "x")
	res := posted(t, s, "owner", environment, `{"action":"unshare","person":"`+keys["admin"]+`","login":"admin"}`)
	if res.Code != 200 || strings.Contains(res.Body.String(), "Kubernetes") {
		t.Errorf("%d %s", res.Code, res.Body)
	}
}

// Catches: a line that names an environment of another team to who may not see it.
func TestALossNamesOnlyWhatWhoAsksMaySee(t *testing.T) {
	s, _ := binding(t, everybody(), alphaNow(keys["owner"], "blue", ""))
	put(t, "nobindings", "x")
	settings, err := s.settings()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(t.Context(), askedKey{}, asked{who: Person{Actor: everybody().Actor(keys["admin"], settings.Issuer)}})
	got := s.taken(ctx, keys["shared"], stillLets, func() ([]where, bool) {
		return []where{{ns: "alpha", Spot: people.Spot{Person: keys["owner"], Team: "blue"}}, {ns: "elsewhere", Spot: people.Spot{Person: keys["owner"], Team: "red"}}}, true
	})
	if want := []string{"Kubernetes still lets them change alpha, 1 more: the server keeps trying to take that away"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	got = s.taken(ctx, keys["shared"], stillLets, func() ([]where, bool) {
		return []where{{ns: "elsewhere", Spot: people.Spot{Person: keys["owner"], Team: "red"}}}, true
	})
	if want := []string{"Kubernetes still lets them change 1 environment: the server keeps trying to take that away"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

// Catches: a block of an owner whose closed environment keeps its binding until the loop gets to it.
func TestAfterABlockTheClosedEnvironmentLosesItsBinding(t *testing.T) {
	s, calls := binding(t, everybody(), alphaNow(keys["owner"], "blue", ""))
	put(t, "after", storedAs(t, changed(state("owner", people.Blocked))))
	put(t, "alphaAfter", closedAs("cleaning", keys["owner"]))
	put(t, "bindings", bindingOf("admin", "global", "owner"))
	res := posted(t, s, "global", "/api/people/"+keys["owner"], `{"action":"block","login":"owner","confirm":"owner"}`)
	if made := madeBindings(); res.Code != 200 || !strings.Contains(made, "delete --raw") || strings.Contains(res.Body.String(), "binding") {
		t.Errorf("%d %s %q\n%s", res.Code, res.Body, made, calls())
	}
}

// Catches: who keeps a key that works told that only their name is left, and a binding that a finalizer keeps told as
// something that the server will take away.
func TestWhatIsSaidOfARightThatStays(t *testing.T) {
	held := strings.Replace(bindingOf("admin", "global", "owner", "shared"), `"uid":"u1"`, `"uid":"u1","deletionTimestamp":"2001-02-03T04:05:06Z","finalizers":["example.com/hold"]`, 1)
	const block, finalizer = `{"action":"block","login":"shared","confirm":"shared"}`, `alpha: rolebinding ploceus-people there has finalizer example.com/hold, which a cluster admin takes off`
	person := "/api/people/" + keys["shared"]
	for name, c := range map[string]struct {
		broken, path, body, bindings, says string
	}{
		"the account stays": {"keeps", person, block, "", "Kubernetes still lets them change alpha: the server keeps trying to take that away"},
		"held, blocked":     {"", person, block, held, "They are still named in the binding of " + finalizer},
		"held, cleaned up": {"", "/api/environments/alpha", `{"action":"clean","confirm":"alpha"}`, held,
			"Kubernetes still lets people change it: rolebinding ploceus-people there has finalizer example.com/hold, which a cluster admin takes off"},
		"held, unshared": {"", "/api/environments/alpha", `{"action":"unshare","person":"` + keys["shared"] + `","login":"shared"}`, held,
			"Kubernetes still lets them change " + finalizer},
	} {
		t.Run(name, func(t *testing.T) {
			s, calls := binding(t, everybody(), alphaNow(keys["owner"], "blue", keys["shared"]))
			put(t, "after", storedAs(t, changed(state("shared", people.Blocked))))
			put(t, "alphaAfter", alphaNow(keys["owner"], "blue", ""))
			if strings.Contains(c.body, `"clean"`) {
				put(t, "alpha", closedAs("", keys["owner"]))
				put(t, "alphaAfter", closedAs("cleaning", keys["owner"]))
			}
			put(t, "bindings", bindingOf("admin", "global", "owner", "shared"))
			if c.bindings != "" {
				put(t, "bindings", c.bindings)
			} else {
				put(t, "stuck", "x")
			}
			if c.broken != "" {
				put(t, c.broken, "x")
			}
			role := "global"
			if c.path != person {
				role = "owner"
			}
			if res := posted(t, s, role, c.path, c.body); res.Code != 200 || !strings.Contains(res.Body.String(), c.says) {
				t.Errorf("%d %s\n%s", res.Code, res.Body, calls())
			}
		})
	}
}

// Catches: a new environment of which the rest failed, with nobody in it until the loop gets to it.
func TestTheBindingIsWrittenAlsoWhenTheRestOfANewEnvironmentFails(t *testing.T) {
	s, calls := binding(t, everybody(), "")
	put(t, "alphaAfter", alphaNow(keys["owner"], "blue", ""))
	put(t, "noapply", "x")
	res := posted(t, s, "owner", "/api/environments/alpha", `{"action":"create","team":"blue"}`)
	if made := lastOfAlpha(madeBindings()); res.Code == 200 || !strings.Contains(made, "person-"+keys["owner"]) {
		t.Errorf("%d %s %q\n%s", res.Code, res.Body, made, calls())
	}
}
