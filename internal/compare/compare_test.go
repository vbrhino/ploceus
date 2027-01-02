package compare

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

type m = map[string]any

func obj(name string, data map[string]string) m { return m{"metadata": m{"name": name}, "data": data} }

func list(items ...m) string {
	raw, _ := json.Marshal(m{"items": items})
	return string(raw)
}

func secret(name string, data map[string]string) m {
	for k, v := range data {
		data[k] = base64.StdEncoding.EncodeToString([]byte(v))
	}
	return obj(name, data)
}

func deployment(name string, containers ...m) m {
	return m{"kind": "Deployment", "metadata": m{"name": name}, "spec": m{"template": m{"spec": m{"containers": containers}}}}
}

func app(env []m, envFrom ...m) m { return m{"name": "app", "env": env, "envFrom": envFrom} }

func lit(name, value string) m { return m{"name": name, "value": value} }

func ref(name, kind, source, key string) m {
	return m{"name": name, "valueFrom": m{kind: m{"name": source, "key": key, "optional": true}}}
}

func records(repos, attempts, infra map[string]string) string {
	return list(obj(kube.ReposState, repos), obj(kube.DeploysState, attempts), obj(kube.InfraState, infra))
}

// read reads two environments of a fake cluster. It holds a file per environment and kind of call; one that isn't there
// makes the call fail.
func read(t *testing.T, files map[string]string) (a, b Environment) {
	t.Helper()
	dir := t.TempDir()
	files["kubectl"] = `#!/bin/sh
cd "` + dir + `"
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1; exit;;
  *ploceus-clock*) printf 2026-01-01T00:00:00Z; exit;;
  *" configmaps/"*) f=records;;
  *" configmap/"*) f=configmaps;;
  *" secret/"*) f=secrets;;
  *" deployments,statefulsets") f=workloads;;
  *) exit 1;;
esac
[ -e "$2.$f" ] || { echo "Error from server (Forbidden)" >&2; exit 1; }
cat "$2.$f"`
	files["demo.yaml"], files["test.yaml"] = "", ""
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	got := [2]Environment{}
	for i, ns := range []string{"demo", "test"} {
		k, err := kube.Developer(ns)
		if err != nil {
			t.Fatal(err)
		}
		if got[i], err = Read(k); err != nil {
			t.Fatal(err)
		}
	}
	return got[0], got[1]
}

func says(r Result) (all []string) {
	for _, v := range r.Variables {
		all = append(all, v.Name+" "+v.Says)
	}
	return all
}

// Catches: the same commit under another ref called a difference, a repository that is only in one left out, a commit
// taken to say what runs although its last deploy failed, goes on or was killed, and a difference of infra that is missed.
func TestRepositoriesAndInfra(t *testing.T) {
	a, b := read(t, map[string]string{
		"demo.records": records(map[string]string{
			"same": `{"commit":"c1","ref":"main"}`, "moved": `{"commit":"c1","ref":"main"}`, "mine": `{"commit":"c1","ref":"main"}`,
			"broke": `{"commit":"c1","ref":"main"}`, "going": `{"commit":"c1","ref":"main"}`, "cut": `{"commit":"c1","ref":"main"}`, "bad": `{"commit":"c1"`, "dirty": `{"commit":"c1"}`,
		}, map[string]string{
			"same":  `{"ended":"x"}`,
			"broke": `{"ended":"x","reason":"boom"}`,
			"going": `{"seen":"2026-01-01T00:00:00Z"}`,
			"cut":   `{"seen":"2025-01-01T00:00:00Z"}`,
		}, map[string]string{kube.InfraKey: `{"version":"1.0.0","components":["redis","kafka"],"shared":["mail","queue"]}`}),
		"demo.workloads": list(),
		"test.records": records(map[string]string{
			"same": `{"commit":"c1","ref":"main"}`, "moved": `{"commit":"c1","ref":"other"}`,
			"broke": `{"commit":"c1","ref":"main"}`, "going": `{"commit":"c1","ref":"main"}`, "cut": `{"commit":"c1","ref":"main"}`, "bad": `{"commit":"c1","ref":"main"}`, "dirty": `{"commit":"c1","ref":"main"}`,
		}, nil, map[string]string{kube.InfraKey: `{"version":"1.1.0","components":["kafka","postgres","queue"]}`}),
		"test.workloads": list(),
	})
	r := Of(a, b)
	got := map[string]string{}
	for _, x := range r.Repos {
		got[x.Name] = fmt.Sprintf("%v/%v %s%s %v", x.A.Deployed, x.B.Deployed, x.A.Last, x.B.Last, x.A.Unread)
	}
	want := map[string]string{"mine": "true/false  false", "broke": "true/true failed false", "going": "true/true running false",
		"cut": "true/true unfinished false", "dirty": "true/true  false", "bad": "true/true  true"}
	if !reflect.DeepEqual(got, want) || r.SameRepos != 2 {
		t.Errorf("%d same, %v", r.SameRepos, got)
	}
	wantInfra := Infra{VersionA: "1.0.0", VersionB: "1.1.0", OnlyA: []string{"mail", "redis"}, OnlyB: []string{"postgres"}, SharedA: []string{"mail", "queue"}}
	if !reflect.DeepEqual(r.Infra, wantInfra) {
		t.Errorf("%+v", r.Infra)
	}
}

// Catches: an applied deploy that failed called failed, a destroy that left part of one called nothing, and a half
// removed deploy that ended well passed over.
func TestWhatTheLastDeployIs(t *testing.T) {
	for _, c := range []struct {
		why     string
		a       kube.Attempt
		state   string
		inRepos bool
		want    string
	}{
		{"failed and applied, still in the records", kube.Attempt{Applied: true}, "failed", true, "not ready"},
		{"failed and applied, gone from the records", kube.Attempt{Applied: true}, "failed", false, "half removed"},
		{"failed before it applied, still in the records", kube.Attempt{}, "failed", true, "failed"},
		{"failed before it applied, gone from the records", kube.Attempt{}, "failed", false, "failed"},
		{"unfinished, still in the records", kube.Attempt{}, "unfinished", true, "unfinished"},
		{"unfinished, gone from the records", kube.Attempt{}, "unfinished", false, "unfinished"},
		{"running and applied, gone from the records", kube.Attempt{Applied: true}, "running", false, "running"},
		{"unreadable", kube.Attempt{}, "unreadable", false, "unreadable"},
		{"done, still in the records", kube.Attempt{}, "done", true, ""},
		{"done and applied, still in the records", kube.Attempt{Applied: true}, "done", true, ""},
		{"done and applied, gone from the records", kube.Attempt{Applied: true}, "done", false, "half removed"},
	} {
		if got := lastOf(c.a, c.state, c.inRepos); got != c.want {
			t.Errorf("%s: %q, want %q", c.why, got, c.want)
		}
	}
}

// Catches: an applied deploy that failed told as failed, and a done one that was half removed left out.
func TestReadWhatBecameOfTheLastDeploy(t *testing.T) {
	a, _ := read(t, map[string]string{
		"demo.records": records(map[string]string{"ready": `{"commit":"c1","ref":"main"}`},
			map[string]string{
				"ready": `{"ended":"x","reason":"s3cr3t-in-reason","applied":true}`,
				"gone":  `{"ended":"x","applied":true}`,
			}, nil),
		"test.records":   records(nil, nil, nil),
		"demo.workloads": list(), "test.workloads": list(),
	})
	if got := a.repos["ready"].Last; got != "not ready" {
		t.Errorf("ready: %q, want not ready", got)
	}
	if got := a.repos["gone"]; got.Last != "half removed" || got.Deployed {
		t.Errorf("gone: %+v", got)
	}
}

// Catches: a workload or container that only one has passed over in silence, "nothing differs" said of it, and its
// variables listed as if the two had it.
func TestWhatOnlyOneHas(t *testing.T) {
	sidecar := m{"name": "proxy", "env": []m{lit("PORT", "1")}}
	a, b := read(t, map[string]string{
		"demo.records": records(nil, nil, nil), "test.records": records(nil, nil, nil),
		"demo.workloads": list(deployment("web", app(nil), sidecar), deployment("worker", app([]m{lit("QUEUE", "q")}))),
		"test.workloads": list(deployment("web", app(nil)), deployment("mail", m{"name": "app"})),
	})
	r := Of(a, b)
	want := []Alone{{"deployment/mail", "", "test"}, {"deployment/web", "proxy", "demo"}, {"deployment/worker", "", "demo"}}
	if !slices.Equal(r.Alone, want) || len(r.Variables) > 0 || !r.Differs() {
		t.Errorf("%+v %q", r.Alone, says(r))
	}
}

// Catches: another winner than in Kubernetes, a prefix that is dropped, the same text called a difference because it
// holds the name of one of the two, the name of the environment called a difference,
// or a word that merely holds it called the same, and a missing key or an optional reference that fails or is passed over.
func TestVariables(t *testing.T) {
	config.Domain = "ploceus.localhost"
	side := func(ns, other string) string {
		env := []m{
			lit("OVER", "env"),
			lit("PROFILE", "test"),
			lit("MAIL", "mail.test.svc"),
			lit("HOST", "redis."+ns+".svc:6379"),
			lit("PATH_OF", "/srv/"+ns+"/data"),
			lit("WEB", "http://hello-"+ns+".ploceus.localhost:18088/"),
			lit("WORD", ns+"nstration"),
			lit("DASH", ns+"-token"),
			lit("OTHERS", "redis."+other+".svc"),
			lit("REF_OF", "$(OVER)"),
			ref("KEY", "secretKeyRef", "s", "key"),
			ref("NONE", "configMapKeyRef", "absent", "key"),
			ref("KEPT", "configMapKeyRef", "first", "nothing"),
			{"name": "FIELD", "valueFrom": m{"fieldRef": m{"fieldPath": "metadata." + ns}}},
			{"name": "LIMIT", "valueFrom": m{"resourceFieldRef": m{"resource": "limits.cpu", "divisor": "1"}}},
		}
		// ORDER differs between the environments in the earlier source only, so it is equal when the later one wins.
		from := []m{{"configMapRef": m{"name": "first"}}, {"prefix": "P_", "configMapRef": m{"name": "first"}}, {"secretRef": m{"name": "last"}}}
		return list(deployment("web", app(env, from...)))
	}
	workloads := map[string]string{}
	for _, ns := range [][2]string{{"demo", "test"}, {"test", "demo"}} {
		workloads[ns[0]] = side(ns[0], ns[1])
	}
	a, b := read(t, map[string]string{
		"demo.records": records(nil, nil, nil), "test.records": records(nil, nil, nil),
		"demo.workloads": workloads["demo"], "test.workloads": workloads["test"],
		"demo.configmaps": list(obj("first", map[string]string{"ORDER": "early", "OVER": "one", "KEPT": "k"})),
		"test.configmaps": list(obj("first", map[string]string{"ORDER": "other", "OVER": "two", "KEPT": "k"})),
		"demo.secrets":    list(secret("s", map[string]string{"key": "v"}), secret("last", map[string]string{"ORDER": "late"})),
		"test.secrets":    list(secret("s", map[string]string{}), secret("last", map[string]string{"ORDER": "late"})),
	})
	got := says(Of(a, b))
	want := []string{"DASH differs", "FIELD differs", "KEY only in demo", "OTHERS differs", "P_ORDER differs", "P_OVER differs", "WORD differs"}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

// Catches: a value in the result or in the reason why something can't be read.
func TestNoValueLeaves(t *testing.T) {
	const leak = "s3cr3t"
	files := map[string]string{}
	for _, ns := range []string{"demo", "test"} {
		files[ns+".records"] = records(nil, nil, nil)
		files[ns+".workloads"] = list(deployment("web", app([]m{lit("LITERAL", leak+"-literal-"+ns+"x")},
			m{"configMapRef": m{"name": "c"}}, m{"secretRef": m{"name": "s"}}, m{"secretRef": m{"name": "broken"}})))
		files[ns+".configmaps"] = list(obj("c", map[string]string{"MAPPED": leak + "-map-" + ns + "x"}))
		files[ns+".secrets"] = list(secret("s", map[string]string{"SECRET": leak + "-secret-" + ns + "x"}),
			obj("broken", map[string]string{"BROKEN": leak + "!not base64"}))
	}
	a, b := read(t, files)
	r := Of(a, b)
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), leak) || strings.Contains(string(raw), base64.StdEncoding.EncodeToString([]byte(leak))[:6]) {
		t.Errorf("a value is in %s", raw)
	}
	want := []string{"BROKEN can't be read in demo", "BROKEN can't be read in test", "LITERAL differs", "MAPPED differs", "SECRET differs"}
	if got := says(r); !slices.Equal(got, want) || r.Variables[0].Why != "Secret broken, key BROKEN isn't valid base64" {
		t.Errorf("%q: %s", got, r.Variables[0].Why)
	}
}

// Catches: a reply that isn't JSON quoted in an error, values and all.
func TestAReplyThatCantBeReadIsNotQuoted(t *testing.T) {
	ok, _ := read(t, map[string]string{"demo.records": records(nil, nil, nil), "test.records": records(nil, nil, nil),
		"demo.workloads": list(), "test.workloads": list()})
	k, err := kube.Developer(ok.Name)
	if err != nil {
		t.Fatal(err)
	}
	dir := os.Getenv("PLOCEUS_HOME")
	if err := os.WriteFile(filepath.Join(dir, "demo.workloads"), []byte(`{"items":[s3cr3t]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(k); err == nil || err.Error() != "the workloads of demo can't be read" {
		t.Error(err)
	}
}

// Catches: what can't be read counted as the same or as only in the other, a source whose variables vanish without a
// word, one that may override an earlier one taken for known, and the rest no longer compared.
func TestWhatCantBeReadIsSaid(t *testing.T) {
	workloads := list(deployment("web", app([]m{lit("OWN", "x"), ref("KEY", "secretKeyRef", "s", "key")},
		m{"configMapRef": m{"name": "c"}}, m{"secretRef": m{"name": "s"}})))
	configMaps := list(obj("c", map[string]string{"EARLIER": "1"}))
	a, b := read(t, map[string]string{
		"demo.records": records(nil, nil, nil), "test.records": list(), // no ConfigMaps of Ploceus at all
		"demo.workloads": workloads, "test.workloads": workloads,
		"demo.configmaps": configMaps, "test.configmaps": configMaps,
		"test.secrets": list(secret("s", map[string]string{"key": "v", "LATER": "2"})),
	})
	r := Of(a, b)
	want := []string{"all from Secret s can't be read in demo", "EARLIER can't be read in demo", "KEY can't be read in demo", "LATER can't be read in demo", "key can't be read in demo"}
	if got := says(r); !slices.Equal(got, want) || r.SameVariables != 1 {
		t.Errorf("%d same, %q", r.SameVariables, got)
	}
	if !slices.Equal(r.ReposUnread, []string{"test"}) || !slices.Equal(r.Infra.Unread, []string{"test"}) {
		t.Errorf("%v %v", r.ReposUnread, r.Infra.Unread)
	}
}

// Catches: "nothing differs" said while one environment's repositories or infra can't be read, or while only its
// version, only what runs centrally or only the fact that infra can't be read stands apart.
func TestWhatIsEnoughToTell(t *testing.T) {
	env := func(name string, repos map[string]Side, infra *kube.Applied) Environment {
		return Environment{Name: name, repos: repos, infra: infra}
	}
	applied := func(version string, components, shared []string) *kube.Applied {
		return &kube.Applied{Version: version, Components: components, Shared: shared}
	}
	alike := func(name string) Environment {
		return env(name, map[string]Side{}, applied("1.0.0", []string{"redis"}, nil))
	}
	if r := Of(alike("demo"), alike("test")); r.Differs() {
		t.Errorf("two alike environments differ: %+v", r)
	}
	noRepos := alike("demo")
	noRepos.repos = nil
	for _, c := range []struct {
		a, b Environment
		why  string
	}{
		{noRepos, alike("test"), "repositories can't be read"},
		{env("demo", map[string]Side{}, nil), alike("test"), "infra can't be read"},
		{env("demo", map[string]Side{}, applied("1.0.0", []string{"redis"}, nil)),
			env("test", map[string]Side{}, applied("1.1.0", []string{"redis"}, nil)), "only the version differs"},
		{env("demo", map[string]Side{}, applied("1.0.0", []string{"redis"}, []string{"mail"})),
			env("test", map[string]Side{}, applied("1.0.0", []string{"redis", "mail"}, nil)), "only what runs centrally differs"},
	} {
		if !Of(c.a, c.b).Differs() {
			t.Errorf("%s: nothing to tell", c.why)
		}
	}
}

// Catches: repositories compared although one environment's can't be read, and a repository without a commit taken to
// say what runs.
func TestRepositoriesThatDontSay(t *testing.T) {
	both := map[string]Side{"web": {Deployed: true, Commit: "c1", Ref: "main"}, "fresh": {Deployed: true, Ref: "main"}}
	if r := Of(Environment{Name: "demo"}, Environment{Name: "test", repos: both}); len(r.Repos) > 0 ||
		!slices.Equal(r.ReposUnread, []string{"demo"}) {
		t.Errorf("%v %v", r.Repos, r.ReposUnread)
	}
	r := Of(Environment{Name: "demo", repos: both}, Environment{Name: "test", repos: both})
	if r.SameRepos != 1 || len(r.Repos) != 1 || r.Repos[0].Name != "fresh" {
		t.Errorf("%d same, %v", r.SameRepos, r.Repos)
	}
}

// Catches: a variable of a source that couldn't be read named as if it came from there, although the prefix of that
// source excludes it.
func TestHiddenSourcesCoverOnlyWhatTheyPrefix(t *testing.T) {
	a := Environment{Name: "demo", workloads: map[string]map[string]container{
		"deployment/web": {"app": container{set: map[string]value{"ONLY": {text: "x"}}}}}}
	b := Environment{Name: "test", workloads: map[string]map[string]container{
		"deployment/web": {"app": container{hidden: []hidden{{"Secret s", "P_", "can't be read"}}}}}}
	got := says(Of(a, b))
	want := []string{"all from Secret s can't be read in test", "ONLY only in demo"}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

// Catches: an empty reply of kubectl taken for a failure, a source that can't be read said of variables outside its
// prefix, and a kind of reference that compare doesn't know passed over in silence.
func TestAnEmptyReplyAndAnUnreadSource(t *testing.T) {
	env := []m{lit("OWN", "x"), {"name": "WEIRD", "valueFrom": m{"nodeFieldRef": m{"fieldPath": "status.podIP"}}}}
	workloads := list(deployment("web", app(env,
		m{"configMapRef": m{"name": "first"}}, m{"prefix": "P_", "secretRef": m{"name": "s"}})))
	a, b := read(t, map[string]string{
		"demo.records": records(nil, nil, nil), "test.records": records(nil, nil, nil),
		"demo.workloads": workloads, "test.workloads": workloads,
		"demo.configmaps": list(obj("first", map[string]string{"FOO": "1", "P_BAR": "2"})),
		"test.configmaps": list(obj("first", map[string]string{"FOO": "1", "P_BAR": "2"})),
		"demo.secrets":    "", // the Secret isn't there: kubectl answers with nothing
	})
	r := Of(a, b)
	want := []string{"all from Secret s can't be read in test", "P_BAR can't be read in test",
		"WEIRD can't be read in demo", "WEIRD can't be read in test"}
	if got := says(r); !slices.Equal(got, want) || r.SameVariables != 2 {
		t.Errorf("%d same, %q", r.SameVariables, got)
	}
}

// Catches: a deploy record that can't be read taken for a repository that says what runs.
func TestADeployRecordThatCantBeRead(t *testing.T) {
	repos := map[string]string{"quiet": `{"commit":"c1","ref":"main"}`}
	attempts := map[string]string{"quiet": "not json"}
	files := map[string]string{"demo.workloads": list(), "test.workloads": list()}
	for _, ns := range []string{"demo", "test"} {
		files[ns+".records"] = records(repos, attempts, nil)
	}
	a, b := read(t, files)
	r := Of(a, b)
	if r.SameRepos != 0 || len(r.Repos) != 1 || r.Repos[0].Name != "quiet" || r.Repos[0].A.Last != "unreadable" {
		t.Errorf("%d same, %v", r.SameRepos, r.Repos)
	}
}

// Catches: a dev workload of one environment told as a workload only it has.
func TestDevWorkloadsAreNotCompared(t *testing.T) {
	web := deployment("web", app(nil))
	dev := deployment("api", app(nil))
	dev["metadata"].(m)["labels"] = m{kube.DevLabel: "web"}
	a, b := read(t, map[string]string{
		"demo.records": records(nil, nil, nil), "test.records": records(nil, nil, nil),
		"demo.workloads": list(web, dev), "test.workloads": list(web),
	})
	if r := Of(a, b); r.Differs() || len(r.Alone) > 0 {
		t.Errorf("%+v", r.Alone)
	}
}

// Catches: a host that is no generated host of its own environment neutralized, which hides a real difference.
func TestOnlyGeneratedHostsAreNeutralized(t *testing.T) {
	config.Domain = "ploceus.localhost"
	files := map[string]string{"demo.records": records(nil, nil, nil), "test.records": records(nil, nil, nil)}
	for _, ns := range []string{"demo", "test"} {
		files[ns+".workloads"] = list(deployment("web", app([]m{lit("URL", "http://a.hello-"+ns+".ploceus.localhost/")})))
	}
	a, b := read(t, files)
	if got := says(Of(a, b)); !slices.Equal(got, []string{"URL differs"}) {
		t.Errorf("%q", got)
	}
}
