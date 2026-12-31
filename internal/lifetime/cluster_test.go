package lifetime

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"sigs.k8s.io/yaml"
)

const absent = `echo 'Error from server (NotFound): namespaces "alpha" not found' >&2; exit 1`

// made is the Namespace of alpha as Claim hands it on.
func made() kube.Namespace {
	var n kube.Namespace
	n.Metadata.Name, n.Metadata.Labels = "alpha", map[string]string{kube.EnvLabel: "true", kube.OwnerLabel: "alice"}
	return n
}

// server is a fake kubectl for a cluster as the server sees it. It answers for the namespace alpha as told, and the
// first "refused" applies fail with the error. It gives the calls, what was applied, and the folder of the credentials.
func server(t *testing.T, namespace, refused, reason string) (calls, applied func() string, home string) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
trap 'case "$*" in *"patch configmap ploceus-activity "*"-o json"*) echo "{}";; esac' EXIT
cd "` + dir + `"; echo "$*" >> calls
case "$*" in
  *"get -o json namespaces "*) echo '{"items":[]}';;
  *"get -o json namespace "*) ` + namespace + `;;
  *"get -o json configmap server-deploys"*) [ ! -f unreadable ] || { echo 'Error from server (Forbidden): no' >&2; exit 1; }; cat settings 2>/dev/null || echo '{}';;
  *"get -o json configmap ploceus-policy"*) echo '{"data":{}}';;
  *"get -o json configmap ploceus-defaults"*) echo 'Error from server (NotFound)' >&2; exit 1;;
  *"apply -f -"*) cat > applied; echo x >> applies; [ $(grep -c x applies) -gt ` + refused + ` ] || { echo '` + reason + `' >&2; exit 1; };;
  *) cat >/dev/null;;
esac`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv(kube.PodKubeconfig, "")
	config.Current = config.Config{SecretStore: "vault", Variables: map[string]string{"TOKEN": "key"}}
	t.Cleanup(func() { config.Current = config.Config{} })
	read := func(name string) func() string {
		return func() string { raw, _ := os.ReadFile(filepath.Join(dir, name)); return string(raw) }
	}
	return read("calls"), read("applied"), dir
}

const forbidden = "Error from server (Forbidden): serviceaccounts is forbidden"

// Catches: the server mints tokens or writes keys; an environment of the server without its variables; a wait for them
// that the time limit of the server cuts off.
func TestCreateForTheServerMakesNoKeyAndWaitsForTheVariables(t *testing.T) {
	calls, applied, home := server(t, absent, "0", "")
	var out strings.Builder
	if err := CreateIn(&out, kube.Cluster{Steady: true, OwnClock: true}, made(), DefaultPolicy); err != nil {
		t.Fatal(err)
	}
	made := calls()
	files, _ := filepath.Glob(filepath.Join(home, "alpha*"))
	if strings.Contains(made, "create token") || len(files) != 0 {
		t.Errorf("files %v, calls %s", files, made)
	}
	if !strings.Contains(applied(), "kind: ExternalSecret") {
		t.Errorf("applied %s", applied())
	}
	if !strings.Contains(made, "externalsecret/ploceus-variables --timeout=150s --request-timeout=160s\n") {
		t.Errorf("calls %s", made)
	}
	if !strings.Contains(out.String(), "no credentials were made: this environment is used through the server\n") || strings.Contains(out.String(), "env create") {
		t.Errorf("answer %q", out.String())
	}
}

// Catches: the records applied over what was made otherwise, which the server has no right to change, so that nothing
// can be made again or opened; and one that is missing left out.
func TestTheRecordsAreMadeOnlyWhenTheyAreMissing(t *testing.T) {
	calls, applied, _ := server(t, absent, "0", "")
	if err := CreateIn(io.Discard, kube.Cluster{}, made(), DefaultPolicy); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{kube.InfraState, kube.ReposState} {
		if strings.Contains(applied(), "{name: "+name+",") || !strings.Contains(calls(), "-n alpha create configmap "+name+"\n") {
			t.Errorf("%s: applied %s, calls %s", name, applied(), calls())
		}
	}
	if !strings.Contains(applied(), "name: ploceus-activity") {
		t.Errorf("the rest of the template: %s", applied())
	}
}

// Catches: a refusal by a policy repeated as if the right were still on its way.
func TestWhatAPolicyRefusesIsNotRepeated(t *testing.T) {
	calls, _, _ := server(t, absent, "2", "Error from server (Forbidden): ValidatingAdmissionPolicy denied")
	if err := CreateIn(io.Discard, kube.Cluster{}, made(), DefaultPolicy); err == nil || strings.Count(calls(), "apply -f -") != 1 {
		t.Error(err, calls())
	}
}

// Catches: a new environment refused to the server, whose rights in it arrive a moment after it was made.
func TestCreateAppliesAgainUntilTheRightsAreThere(t *testing.T) {
	calls, _, _ := server(t, absent, "2", forbidden)
	if err := CreateIn(io.Discard, kube.Cluster{}, made(), DefaultPolicy); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(calls(), "apply -f -"); n != 3 {
		t.Errorf("applied %d times", n)
	}
}

// Catches: an error that no waiting solves, repeated until the person gives up.
func TestCreateRepeatsOnlyWhatIsForbidden(t *testing.T) {
	calls, _, _ := server(t, absent, "2", "error: invalid manifest")
	if err := CreateIn(io.Discard, kube.Cluster{}, made(), DefaultPolicy); err == nil || strings.Count(calls(), "apply -f -") != 1 {
		t.Error(err, calls())
	}
}

// Catches: an environment that is made again gets its Namespace written, which changes its times, person or team, an
// answer that drops the times that an admin gave it, or one that names a command which the API server now refuses.
func TestAnEnvironmentThatExistsKeepsItsNamespace(t *testing.T) {
	calls, applied, _ := server(t, `echo '{"metadata":{"name":"alpha","labels":{"ploceus.dev/env":"true","ploceus.dev/owner":"alice","ploceus.dev/person":"k1","ploceus.dev/team":"blue"},"annotations":{"ploceus.dev/delete-after":"30d","ploceus.dev/sleep-after":"2h"}}}'`, "0", "")
	n, err := Claim(kube.Cluster{}, "alpha", Holder{Person: "k1", Team: "blue", Owner: "alice-renamed"}, anyRoom)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := CreateIn(&out, kube.Cluster{}, n, DefaultPolicy); err != nil {
		t.Fatal(err)
	}
	if doc, made := applied(), calls(); strings.Contains(doc, "kind: Namespace") || strings.Contains(made, "create -f -") || strings.Contains(made, "label namespace") {
		t.Errorf("applied %s, calls %s", doc, made)
	}
	if said := out.String(); !strings.Contains(said, "2h") || !strings.Contains(said, "30d") || strings.Contains(said, "env create") {
		t.Errorf("answer %q", out.String())
	}
}

// Catches: an environment taken over by a name, one without a person taken, one of another team or person finished, a
// namespace that isn't ours or is going away written into, one that can't be asked about taken for absent, and of two at
// once the second winning.
func TestClaim(t *testing.T) {
	mine := Holder{Person: "k1", Team: "blue", Owner: "alice"}
	ours := func(labels, more string) string {
		return `{"metadata":{"name":"alpha",` + more + `"labels":{"ploceus.dev/env":"true","ploceus.dev/owner":"alice"` + labels + `}}}`
	}
	const same = `,"ploceus.dev/person":"k1","ploceus.dev/team":"blue"`
	for name, c := range map[string]struct{ found, want string }{
		"absent":        {"", ""},
		"mine":          {ours(same, ""), ""},
		"not ours":      {`{"metadata":{"name":"alpha","labels":{"ploceus.dev/person":"k1","ploceus.dev/team":"blue"}}}`, "is not a Ploceus environment"},
		"going away":    {ours(same, `"deletionTimestamp":"2030-01-01T00:00:00Z",`), "is still being deleted"},
		"no person":     {ours("", ""), "has no person: a cluster admin finishes it: ploceus env create alpha --owner alice"},
		"the same name": {ours(`,"ploceus.dev/person":"k2","ploceus.dev/team":"blue"`, ""), "belongs to another person, shown as alice; pick another name"},
		"another team":  {ours(`,"ploceus.dev/person":"k1","ploceus.dev/team":"red"`, ""), "belongs to team red, not to team blue; pick team red"},
		"not answered":  {"broken", "Unable to connect"},
	} {
		// Twice: found at the first look, and made by somebody else between the look and the create.
		for _, late := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", meanwhile"}[late], func(t *testing.T) {
				dir := t.TempDir()
				script := `#!/bin/sh
trap 'case "$*" in *"patch configmap ploceus-activity "*"-o json"*) echo "{}";; esac' EXIT
cd "` + dir + `"; echo "$*" >> calls
case "$*" in
  *"get -o json namespaces "*) echo '{"items":[]}';;
  *"get -o json namespace "*) [ ! -f broken ] || { echo 'Unable to connect to the server' >&2; exit 1; }; [ -f there ] && cat there || { echo 'Error from server (NotFound): namespaces "alpha" not found' >&2; exit 1; };;
  *"create -f -"*) cat > made; if [ -f later ]; then mv later there; fi; [ ! -f there ] || { echo 'Error from server (AlreadyExists): namespaces "alpha" already exists' >&2; exit 1; };;
esac`
				file := "there"
				switch {
				case c.found == "broken":
					file = "broken"
				case late:
					file = "later"
				}
				for name, text := range map[string]string{"kubectl": script, file: c.found} {
					if text != "" {
						if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
							t.Fatal(err)
						}
					}
				}
				t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
				n, err := Claim(kube.Cluster{}, "alpha", mine, anyRoom)
				if c.want == "" && (err != nil || n.Metadata.Labels[kube.PersonLabel] != "k1" || n.Metadata.Labels[kube.TeamLabel] != "blue" || n.Metadata.Name != "alpha") {
					t.Fatalf("%+v %v", n, err)
				}
				if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
					t.Fatalf("%v", err)
				}
				made, _ := os.ReadFile(filepath.Join(dir, "made"))
				if tried := c.found == "" || late && c.found != "broken"; tried != (len(made) > 0) {
					t.Errorf("made %s", made)
				}
				if len(made) > 0 && (!strings.Contains(string(made), "kind: Namespace") || strings.Contains(string(made), "kind: RoleBinding")) {
					t.Errorf("made %s", made)
				}
			})
		}
	}
}

// Catches: a Namespace made for nobody, or without a team, which nobody could ever finish or take out of a team.
func TestAClaimIsForAPersonInATeam(t *testing.T) {
	calls, _, _ := server(t, absent, "0", "")
	for _, h := range []Holder{{Team: "blue"}, {Person: "k1"}} {
		if _, err := Claim(kube.Cluster{}, "alpha", h, anyRoom); err == nil {
			t.Errorf("%+v", h)
		}
	}
	if made := calls(); made != "" {
		t.Errorf("calls %s", made)
	}
}

// Catches: a name that reads as a number or a truth, which Kubernetes refuses as a label.
func TestNamesInTheTemplate(t *testing.T) {
	for _, name := range []string{"123", "true", "1e5"} {
		namespace, _, err := render(values{NS: "alpha", Owner: name, Person: name, Team: name})
		if err != nil {
			t.Fatal(err)
		}
		var n struct {
			Metadata struct{ Labels map[string]any }
		}
		if err := yaml.Unmarshal(namespace, &n); err != nil {
			t.Fatal(err)
		}
		for _, label := range []string{kube.OwnerLabel, kube.PersonLabel, kube.TeamLabel} {
			if n.Metadata.Labels[label] != name {
				t.Errorf("%s: %s is %#v", name, label, n.Metadata.Labels[label])
			}
		}
	}
}

// Catches: an environment with a person that gets the account developer and its binding again, when the server makes or
// opens it or a cluster admin makes it again; and one without a person that loses them.
func TestOnlyAnEnvironmentWithoutAPersonGetsTheAccountDeveloper(t *testing.T) {
	const account, bound = "metadata: {name: developer, namespace: alpha}\n", "subjects: [{kind: ServiceAccount, name: developer, namespace: alpha}]"
	for name, person := range map[string]string{"with a person": "k1", "a person label that is empty": "", "without": "-"} {
		n, label := made(), ""
		if person != "-" {
			n.Metadata.Labels[kube.PersonLabel], label = person, `,"ploceus.dev/person":"`+person+`"`
		}
		for how, create := range map[string]func() error{
			"CreateIn": func() error { return CreateIn(io.Discard, kube.Cluster{}, n, DefaultPolicy) },
			// What comes after the apply, the files of a key, isn't what this is about.
			"Create": func() error { _ = Create(io.Discard, "alpha", "alice", nil); return nil },
		} {
			_, applied, _ := server(t, `echo '{"metadata":{"name":"alpha","labels":{"ploceus.dev/env":"true","ploceus.dev/owner":"alice"`+label+`}}}'`, "0", "")
			if err := create(); err != nil {
				t.Fatal(name, how, err)
			}
			doc, want := applied(), 0
			if person == "-" {
				want = 1
			}
			if strings.Count(doc, account) != 2*want || strings.Count(doc, bound) != want || !strings.Contains(doc, "name: ploceus-activity") {
				t.Errorf("%s, %s: %s", name, how, doc)
			}
		}
	}
}

func anyRoom() error { return nil }

// Catches: a pair whose addresses can't be told apart, in one direction only, or a name that merely ends like another.
func TestTheNamesThatClash(t *testing.T) {
	for _, c := range []struct{ new, there, want string }{
		{"b", "a-b", "a-b"},
		{"a-b", "b", "b"},
		{"x-a-b", "a-b", "a-b"},
		{"b", "ab", ""},
		{"ab", "b", ""},
		{"a-b", "a", ""},
		{"alpha", "alpha", ""}, // the same one, which is made again
	} {
		var there kube.Namespace
		there.Metadata.Name = c.there
		if got := clashes(c.new, []kube.Namespace{made(), there}); got != c.want {
			t.Errorf("%s beside %s: %q", c.new, c.there, got)
		}
	}
}

// Catches: a pair that is made by Claim or Create, also when the other one came between two tries; something written
// before the refusal; the room of a team asked first; a list that can't be read taken for no other environments; and
// an environment of a pair that can't be made again.
func TestNoNewEnvironmentBesideOneItsNameClashesWith(t *testing.T) {
	const there = `{"items":[{"metadata":{"name":"x-alpha","deletionTimestamp":"2030-01-01T00:00:00Z","labels":{"ploceus.dev/env":"true"}}}]}`
	const ours = `{"metadata":{"name":"alpha","labels":{"ploceus.dev/env":"true","ploceus.dev/owner":"alice","ploceus.dev/person":"k1","ploceus.dev/team":"blue"}}}`
	for name, c := range map[string]struct {
		ns, list string
		late     bool   // the other one comes after the first look, and the Namespace of another is gone again
		found    string // the Namespace itself, when it is there
		want     string // the other one; "-": the list can't be read
	}{
		"shorter":     {"alpha", there, false, "", "x-alpha"},
		"longer":      {"x-alpha", `{"items":[{"metadata":{"name":"alpha"}}]}`, false, "", "alpha"},
		"second try":  {"alpha", there, true, "", "x-alpha"},
		"no list":     {"alpha", "", false, "", "-"},
		"made again":  {"alpha", there, false, ours, ""},
		"nothing yet": {"alpha", `{"items":[]}`, false, "", ""},
	} {
		for _, how := range []string{"Claim", "Create"} {
			if how == "Create" && c.late {
				continue
			}
			t.Run(name+" "+how, func(t *testing.T) {
				calls, _, dir := server(t, absent, "0", "")
				script := `#!/bin/sh
trap 'case "$*" in *"patch configmap ploceus-activity "*"-o json"*) echo "{}";; esac' EXIT
cd "` + dir + `"; echo "$*" >> calls
case "$*" in
  *"get -o json namespaces "*) if [ -f late ]; then rm late; echo '{"items":[]}'; elif [ -f list ]; then cat list; else echo 'Unable to connect to the server' >&2; exit 1; fi;;
  *"get -o json namespace "*) [ -f found ] && cat found || { echo 'Error from server (NotFound): not found' >&2; exit 1; };;
  *"get -o json configmap server-deploys"*) echo '{}';;
  *"get -o json configmap ploceus-policy"*) echo '{"data":{}}';;
  *"get -o json configmap ploceus-defaults"*) echo 'Error from server (NotFound)' >&2; exit 1;;
  *"create -f -"*) cat >/dev/null; [ ! -f raced ] || { rm raced; echo 'Error from server (AlreadyExists): already exists' >&2; exit 1; };;
  *) cat >/dev/null;;
esac`
				files := map[string]string{"kubectl": script, "list": c.list, "found": c.found}
				if c.late {
					files["late"], files["raced"] = "x", "x"
				}
				for file, text := range files {
					if text == "" {
						continue
					}
					if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				asked := 0
				var err error
				if how == "Claim" {
					_, err = Claim(kube.Cluster{}, c.ns, Holder{Person: "k1", Team: "blue", Owner: "alice"}, func() error { asked++; return nil })
				} else {
					// What comes after the apply isn't what this is about.
					err = Create(io.Discard, c.ns, "alice", nil)
					if c.want == "" && strings.Contains(calls(), "apply -f -") {
						err = nil
					}
				}
				var clash Clash
				switch {
				case c.want == "" && err != nil:
					t.Fatal(err, calls())
				case c.want == "-" && (err == nil || !strings.Contains(err.Error(), "Unable to connect")):
					t.Fatal(err)
				case c.want != "" && c.want != "-" && (!errors.As(err, &clash) || clash.Other != c.want || !strings.Contains(err.Error(), `beside environment "`+c.want+`"`) || !strings.Contains(err.Error(), "pick another name")):
					t.Fatal(err)
				}
				creates := 0
				if how == "Claim" && c.found == "" && c.want == "" || c.late {
					creates = 1
				}
				made := calls()
				if got := strings.Count(made, "create -f -"); got != creates || how == "Claim" && asked != creates {
					t.Errorf("%d creates, room asked %d: %s", got, asked, made)
				}
				if c.want != "" && strings.Contains(made, "apply") {
					t.Errorf("written: %s", made)
				}
			})
		}
	}
}

// Catches: a new environment of the server that is open until the next round of the loop, and one that gets a policy of
// an address that nobody set.
func TestANewEnvironmentIsClosedToTheMachineBeforeItsFirstPod(t *testing.T) {
	for given, machine := range map[string]bool{"192.168.65.254:18088": true, "": false} {
		t.Setenv("PLOCEUS_MACHINE", given)
		_, applied, _ := server(t, absent, "0", "")
		if err := CreateIn(io.Discard, kube.Cluster{}, made(), DefaultPolicy); err != nil {
			t.Fatal(err)
		}
		if got := applied(); !strings.Contains(got, `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"ploceus-machine","namespace":"alpha"}`) ||
			!strings.Contains(got, "169.254.0.0/16") || strings.Contains(got, "192.168.65.254/32") != machine {
			t.Errorf("%q: %s", given, got)
		}
	}
	t.Setenv("PLOCEUS_MACHINE", "nonsense")
	calls, _, _ := server(t, absent, "0", "")
	if err := CreateIn(io.Discard, kube.Cluster{}, made(), DefaultPolicy); err == nil || strings.Contains(calls(), "apply") {
		t.Error("made without it:", err, calls())
	}
}

// Catches: an environment that could take the hosts of the shared infra, x-ploceus-shared ending on -shared.
func TestTheNameOfTheSharedInfraIsTaken(t *testing.T) {
	for ns, taken := range map[string]bool{"shared": true, "x-ploceus-shared": true, "ploceus": false, "share": false} {
		calls, _, dir := server(t, absent, "0", "")
		script := "#!/bin/sh\ntrap 'case \"$*\" in *\"patch configmap ploceus-activity \"*\"-o json\"*) echo \"{}\";; esac' EXIT\ncd \"" + dir + "\"; echo \"$*\" >> calls\ncase \"$*\" in\n*\"get -o json namespaces \"*) echo '{\"items\":[]}';;\n" +
			"*\"get -o json namespace \"*) echo 'Error from server (NotFound): not found' >&2; exit 1;;\n*) cat >/dev/null;;\nesac\n"
		if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := Claim(kube.Cluster{}, ns, Holder{Person: "k1", Team: "blue", Owner: "alice"}, func() error { return nil })
		if (err != nil) != taken || taken && !strings.Contains(err.Error(), "the shared infra in ploceus-shared; pick another name") || taken == strings.Contains(calls(), "create -f -") {
			t.Errorf("%s: %v", ns, err)
		}
	}
}

const door = `{"namespace":"gateway","labels":{"app":"door"}}`

// doors is the entry of the applied policy for the setting door.
const doors = "        - namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: gateway}}\n          podSelector: {matchLabels: {app: door}}"

// Catches: the laptop writing the default, or its own variable, over the setting of the cluster; and an environment made
// without knowing it.
func TestCreateTakesTheIngressControllerOfTheCluster(t *testing.T) {
	existing := `echo '{"metadata":{"name":"alpha","labels":{"ploceus.dev/env":"true","ploceus.dev/owner":"alice"},"annotations":{"ploceus.dev/sleep-after":"1h"}}}'`
	t.Setenv("PLOCEUS_INGRESS", `{"namespace":"mine","labels":{"a":"b"}}`)
	for name, namespace := range map[string]string{"new": absent, "made again": existing} {
		t.Run(name, func(t *testing.T) {
			calls, applied, dir := server(t, namespace, "0", "")
			write := func(file, text string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write("settings", `{"data":{"PLOCEUS_INGRESS":`+strconv.Quote(door)+`}}`)
			_ = Create(io.Discard, "alpha", "alice", nil) // what comes after the apply, the files of a key, isn't what this is about
			if !strings.Contains(applied(), doors) || !strings.Contains(calls(), "-n ploceus-system get -o json configmap server-deploys\n") {
				t.Errorf("%s\n%s", applied(), calls())
			}
			for why, spoil := range map[string]func(){
				"unreadable": func() { write("unreadable", "") },
				"wrong":      func() { write("settings", `{"data":{"PLOCEUS_INGRESS":"{}"}}`) },
			} {
				_ = os.Remove(filepath.Join(dir, "unreadable"))
				spoil()
				was := len(calls())
				err := Create(io.Discard, "alpha", "alice", nil)
				if err == nil || !strings.Contains(err.Error(), `environment "alpha" isn't made`) {
					t.Errorf("%s: %v", why, err)
				}
				for _, verb := range []string{"apply", "patch", "annotate", "create"} {
					if strings.Contains(calls()[was:], verb) {
						t.Errorf("%s: written: %s", why, calls()[was:])
					}
				}
			}
		})
	}
}

// Catches: the server writing the default although the chart says otherwise, or going on with a wrong setting.
func TestCreateForTheServerTakesItsVariable(t *testing.T) {
	t.Setenv("PLOCEUS_INGRESS", door)
	calls, applied, _ := server(t, absent, "0", "")
	if err := CreateIn(io.Discard, kube.Cluster{}, made(), DefaultPolicy); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(applied(), doors) || strings.Contains(calls(), "server-deploys") {
		t.Errorf("%s\n%s", applied(), calls())
	}
	t.Setenv("PLOCEUS_INGRESS", "nonsense")
	calls, _, _ = server(t, absent, "0", "")
	if err := CreateIn(io.Discard, kube.Cluster{}, made(), DefaultPolicy); err == nil || strings.Contains(calls(), "apply") {
		t.Error("made with it:", err, calls())
	}
}

// Catches: an environment that takes the namespace of the ingress controller before that is there, by the server or by a
// cluster admin; and one that was there before the setting and can't be made again.
func TestNoNewEnvironmentInTheNamespaceOfTheIngressController(t *testing.T) {
	const ours = `echo '{"metadata":{"name":"gateway","labels":{"ploceus.dev/env":"true","ploceus.dev/owner":"alice"}}}'`
	t.Setenv("PLOCEUS_INGRESS", door)
	holder := Holder{Person: "k1", Team: "blue", Owner: "alice"}
	for how, create := range map[string]func() error{
		"Claim":  func() error { _, err := Claim(kube.Cluster{}, "gateway", holder, anyRoom); return err },
		"Create": func() error { return Create(io.Discard, "gateway", "alice", nil) },
	} {
		calls, _, dir := server(t, absent, "0", "")
		if err := os.WriteFile(filepath.Join(dir, "settings"), []byte(`{"data":{"PLOCEUS_INGRESS":`+strconv.Quote(door)+`}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		err := create()
		if taken := (OfTheIngress{}); !errors.As(err, &taken) || !strings.Contains(err.Error(), "pick another name") {
			t.Errorf("%s: %v", how, err)
		}
		if made := calls(); strings.Contains(made, "apply") || strings.Contains(made, "create") {
			t.Errorf("%s: written: %s", how, made)
		}
	}
	_, applied, dir := server(t, ours, "0", "")
	if err := os.WriteFile(filepath.Join(dir, "settings"), []byte(`{"data":{"PLOCEUS_INGRESS":`+strconv.Quote(door)+`}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = Create(io.Discard, "gateway", "alice", nil) // what comes after the apply isn't what this is about
	if applied() == "" {
		t.Error("one that is there isn't made again")
	}
}
