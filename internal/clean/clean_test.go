package clean

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"sigs.k8s.io/yaml"
)

// cleaned is all that a clean-up leaves of lived.
var cleaned = []string{"ConfigMap/mine", "ConfigMap/ploceus-activity", "ConfigMap/ploceus-infra", "ConfigMap/ploceus-repos",
	"RoleBinding/ploceus-server", "ServiceAccount/default"}

// Catches: a kind that is passed over, a workload that is skipped because it is kept awake, the binding of the server
// taken, the account of before kept, or the new one deleted for ever.
func TestPlanOfACleanUp(t *testing.T) {
	var n kube.Namespace
	n.Metadata.Labels = map[string]string{kube.ClosedLabel: kube.Cleaning}
	n.Metadata.Annotations = map[string]string{kube.DefaultNote: "uid-default"}
	things := lived().Things
	var all []Object
	for _, thing := range things {
		if thing.Kind != "ConfigMap" {
			o := Object{APIVersion: thing.APIVersion, Kind: thing.Kind}
			o.Metadata.Name, o.Metadata.UID = thing.Metadata.Name, thing.Metadata.UID
			if thing.RoleRef != nil {
				o.RoleRef, o.Subjects = *thing.RoleRef, thing.Subjects
			}
			all = append(all, o)
		}
	}
	slices.Reverse(all)
	var got []string
	for _, o := range plan(n, all, time.Now()).delete {
		got = append(got, o.Kind+"/"+o.Metadata.Name)
	}
	want := []string{"Deployment/web", "StatefulSet/db", "DaemonSet/agent", "ReplicaSet/web-1", "ReplicationController/old", "CronJob/nightly",
		"Job/once", "Pod/bare", "ExternalSecret/ploceus-variables", "PushSecret/out", "RoleBinding/mine", "RoleBinding/developer",
		"ServiceAccount/developer", "ServiceAccount/admin-of-mine", "ServiceAccount/default"}
	if !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
}

// Catches: an account default of before that stays, and with it every token that was made of it.
func TestAnOldDefaultAccountCounts(t *testing.T) {
	var n kube.Namespace
	n.Metadata.Labels = map[string]string{kube.ClosedLabel: kube.Cleaning}
	n.Metadata.Annotations = map[string]string{kube.DefaultNote: "old"}
	account := Object{Kind: "ServiceAccount"}
	account.Metadata.Name, account.Metadata.UID = "default", "old"
	if got := plan(n, []Object{account}, time.Now()); len(got.delete) != 1 || got.next != "" {
		t.Errorf("of before: %+v", got)
	}
	account.Metadata.UID = "new"
	if got := plan(n, []Object{account}, time.Now()); len(got.delete) != 0 || got.next != kube.Settling || !got.records {
		t.Errorf("new: %+v", got)
	}
}

// Catches: "Open" offered while a token of before is still taken, or with something that came back since nothing was left.
func TestCleanOnlyAfterTheTokensAreDead(t *testing.T) {
	now := time.Now().UTC()
	var n kube.Namespace
	n.Metadata.Labels = map[string]string{kube.ClosedLabel: kube.Settling}
	pod := Object{Kind: "Pod"}
	for name, c := range map[string]struct {
		since string
		there []Object
		next  string
	}{
		"just now":       {now.Add(-14 * time.Second).Format(time.RFC3339), nil, ""},
		"long enough":    {now.Add(-16 * time.Second).Format(time.RFC3339), nil, kube.Clean},
		"a pod is back":  {now.Add(-time.Hour).Format(time.RFC3339), []Object{pod}, kube.Cleaning},
		"no time noted":  {"", nil, kube.Cleaning},
		"not yet, a pod": {now.Format(time.RFC3339), []Object{pod}, kube.Cleaning},
	} {
		n.Metadata.Annotations = map[string]string{kube.SettlingNote: c.since}
		if got := plan(n, c.there, now); got.next != c.next {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// Catches: a clean-up that gets stuck, leaves something or ends otherwise when a call fails or the server stops after it.
func TestItGoesOnAfterEveryStep(t *testing.T) {
	k, state, change := cluster(t, lived())
	if err := passes(k, state, 10); err != nil {
		t.Fatal(err)
	}
	done := state()
	if !slices.Equal(present(done), cleaned) || labels(done)[kube.ClosedLabel] != kube.Clean {
		t.Fatalf("%v %v", present(done), labels(done))
	}
	for at := 1; at <= len(done.Calls); at++ {
		change(func(s *fake) { *s = lived(); s.FailAt = at })
		if err := passes(k, state, 14); err != nil {
			t.Errorf("call %d: %v", at, err)
		}
		if got := state(); !slices.Equal(present(got), cleaned) || labels(got)[kube.ClosedLabel] != kube.Clean {
			t.Errorf("after call %d (%s): %v %v", at, done.Calls[at-1], present(got), labels(got))
		}
	}
}

// Catches: what a clean-up takes away and keeps: a record of before, an old version of infra that may be taken back,
// no mark for the next deploy, a forged name shown, and a StatefulSet that takes its volumes along.
func TestWhatACleanUpNotes(t *testing.T) {
	s := lived()
	s.Things[s.find("ConfigMap", "ploceus-repos")].Data = map[string]any{"shop": "{}", "<img>": "{}", strings.Repeat("a", 41): "{}"}
	k, state, _ := cluster(t, s)
	if err := passes(k, state, 10); err != nil {
		t.Fatal(err)
	}
	done := state()
	notes := done.Namespace.Metadata.Annotations
	if notes[kube.ReposNote] != "shop" || notes[kube.DefaultNote] != "uid-default" {
		t.Errorf("%v", notes)
	}
	infra := done.Things[done.find("ConfigMap", "ploceus-infra")].Data[kube.InfraKey]
	if infra != `{"chart":"oci://charts/infra","version":"1.2.0","components":[],"workloads":null,"cleaned":true}` {
		t.Errorf("%v", infra)
	}
	if repos := done.Things[done.find("ConfigMap", "ploceus-repos")].Data; len(repos) != 0 {
		t.Errorf("%v", repos)
	}
	for _, call := range done.Calls {
		if strings.HasPrefix(call, "delete --raw /apis/") && !strings.Contains(call, `"propagationPolicy":"Orphan"`) {
			t.Error(call)
		}
		if strings.Contains(call, "/pods/") && !strings.Contains(call, `"gracePeriodSeconds":30`) {
			t.Error(call)
		}
	}
}

// Catches: a version that is no version kept, which every deploy of infra then trips over.
func TestOnlyAVersionThatCanBeIsNoted(t *testing.T) {
	for _, record := range []string{"", "{", `{"version":"latest"}`, `{"version":"1.0.0","chart":"` + strings.Repeat("x", 201) + `"}`} {
		if got := chartOf(record); got != "" {
			t.Errorf("%.40s: %s", record, got)
		}
	}
}

// Catches: the time of the activity record started again with every pass, so that one which never gets clean never expires.
func TestLastIsWrittenOnce(t *testing.T) {
	stuck := lived()
	stuck.Things[stuck.find("Pod", "bare")].Metadata.Finalizers = []string{"example.com/hold"}
	for name, s := range map[string]fake{"stuck": stuck, "to its end": lived()} {
		k, state, _ := cluster(t, s)
		_ = passes(k, state, 8)
		var made []string
		for _, call := range state().Calls {
			if strings.HasPrefix(call, "create configmap ploceus-activity ") {
				made = append(made, call)
			}
		}
		if len(made) != 1 || !strings.Contains(made[0], "--from-literal=last=") || strings.Contains(made[0], "2001") {
			t.Errorf("%s: %v", name, made)
		}
	}
}

// Catches: a clean-up that waits without saying for what, or says so at once, while pods still end.
func TestWhatComesBackIsNamed(t *testing.T) {
	for want, change := range map[string]func(*fake){
		"pod bare has finalizer example.com/hold, which a cluster admin takes off": func(s *fake) {
			s.Things[s.find("Pod", "bare")].Metadata.Finalizers = []string{"orphan", "example.com/hold"}
		},
		"pod bare comes back": func(s *fake) { s.Returns = append(s.Returns, "Pod/bare") },
	} {
		s := lived()
		change(&s)
		k, state, set := cluster(t, s)
		_ = passes(k, state, 3)
		if left := state().Namespace.Metadata.Annotations[kube.LeftNote]; left != "" {
			t.Errorf("at once: %s", left)
		}
		set(func(s *fake) {
			s.Namespace.Metadata.Annotations[kube.CleanSinceNote] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
		})
		_ = passes(k, state, 3)
		got := state()
		if left, _, _ := strings.Cut(got.Namespace.Metadata.Annotations[kube.LeftNote], ", and "); left != want && !strings.HasPrefix(left, want+", ") || labels(got)[kube.ClosedLabel] != kube.Cleaning {
			t.Errorf("want %q, left %q, %v", want, left, labels(got))
		}
	}
}

// Catches: what is left not said because one deletion fails every time.
func TestWhatCantBeDeletedIsNamed(t *testing.T) {
	s := lived()
	s.Broken = "/deployments/web"
	s.Namespace.Metadata.Annotations[kube.CleanSinceNote] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	k, state, _ := cluster(t, s)
	err := passes(k, state, 3)
	got := state()
	if err == nil || got.Namespace.Metadata.Annotations[kube.LeftNote] != "deployment web is still there" || labels(got)[kube.ClosedLabel] != kube.Cleaning {
		t.Error(err, got.Namespace.Metadata.Annotations)
	}
}

// Catches: a record that somebody holds, which keeps what runs from being stopped, or is still there when it is opened.
func TestARecordThatIsHeld(t *testing.T) {
	for _, record := range []string{"ploceus-activity", "ploceus-repos", "ploceus-leftovers"} {
		s := lived()
		s.Things[s.find("ConfigMap", record)].Metadata.Finalizers = []string{"example.com/hold"}
		k, state, set := cluster(t, s)
		err := passes(k, state, 8)
		got := state()
		want := "configmap " + record + " has finalizer example.com/hold, which a cluster admin takes off"
		if err == nil || got.find("Pod", "bare") >= 0 || labels(got)[kube.ClosedLabel] != kube.Cleaning || got.Namespace.Metadata.Annotations[kube.LeftNote] != want {
			t.Errorf("%s: %v %v %v", record, err, present(got), got.Namespace.Metadata.Annotations)
		}
		set(func(s *fake) { s.Things[s.find("ConfigMap", record)].Metadata.Finalizers = nil })
		if err := passes(k, state, 6); err != nil || labels(state())[kube.ClosedLabel] != kube.Clean {
			t.Errorf("%s, let go: %v %v", record, err, labels(state()))
		}
	}
}

// Catches: a cluster without External Secrets that never gets clean, or one with a store of which the lists are passed
// over.
func TestNoKindOfExternalSecrets(t *testing.T) {
	s := lived()
	s.NoSecrets = true
	k, state, set := cluster(t, s)
	if err := passes(k, state, 10); err != nil || labels(state())[kube.ClosedLabel] != kube.Clean {
		t.Fatal(err, labels(state()))
	}
	set(func(now *fake) { *now = s })
	config.Current.SecretStore = "vault"
	if err := passes(k, state, 6); err == nil || labels(state())[kube.ClosedLabel] != kube.Cleaning {
		t.Error("with a store", err, labels(state()))
	}
}

// Catches: a list that can't be read taken for an empty one.
func TestAListThatCantBeReadIsNeverClean(t *testing.T) {
	for _, broken := range []string{"get -o json deployments,", "get -o json externalsecrets", "get -o json pushsecrets", "create configmap ploceus-fence"} {
		s := lived()
		s.Things, s.Broken = nil, broken
		s.Namespace.Metadata.Annotations[kube.DefaultNote] = "-"
		k, state, _ := cluster(t, s)
		err := passes(k, state, 4)
		if err == nil || labels(state())[kube.ClosedLabel] != kube.Cleaning {
			t.Errorf("%s: %v %v", broken, err, labels(state()))
		}
	}
}

// Catches: a clean-up that starts before the API server refuses what is made there, so that it can't end.
func TestItWaitsForTheFence(t *testing.T) {
	s := lived()
	s.Unfenced = true
	k, state, _ := cluster(t, s)
	if err := pass(k, namespace(state()), time.Now()); err == nil || len(state().Calls) != 1 {
		t.Error(err, state().Calls)
	}
}

// Catches: the loop working on what it has no business with: an open one, one that a cluster admin closed, one that is
// clean, which is being opened perhaps, or one that is being deleted.
func TestTheLoopLeavesTheOthers(t *testing.T) {
	for name, change := range map[string]func(*fake){
		"open":          func(s *fake) { delete(s.Namespace.Metadata.Labels, kube.ClosedLabel) },
		"closed":        func(s *fake) { s.Namespace.Metadata.Labels[kube.ClosedLabel] = "true" },
		"clean":         func(s *fake) { s.Namespace.Metadata.Labels[kube.ClosedLabel] = kube.Clean },
		"being deleted": func(s *fake) { s.Namespace.Metadata.DeletionTimestamp = "2026-01-01T00:00:00Z" },
	} {
		s := lived()
		change(&s)
		k, state, _ := cluster(t, s)
		if err := round(k, nil); err != nil || len(state().Calls) != 1 {
			t.Error(name, err, state().Calls)
		}
	}
}

// Catches: an environment without the binding of the server that says nothing of why it stays closed, or goes on saying it.
func TestWithoutTheBindingItSaysWhatToDo(t *testing.T) {
	s := lived()
	s.Unbound = true
	k, state, set := cluster(t, s)
	err := passes(k, state, 3)
	got := state()
	if left := got.Namespace.Metadata.Annotations[kube.LeftNote]; err == nil || !strings.Contains(left, "kubectl -n alpha create rolebinding ploceus-server") ||
		labels(got)[kube.ClosedLabel] != kube.Cleaning {
		t.Error(err, left)
	}
	set(func(s *fake) { s.Unbound = false })
	_ = passes(k, state, 2)
	if left := state().Namespace.Metadata.Annotations[kube.LeftNote]; left != "" {
		t.Error(left)
	}
}

// Catches: a pod that is ending, or one that was never tried, said to come back, so that somebody looks for what makes it;
// a finalizer named of what nobody deleted yet, as External Secrets has one on everything.
func TestWhyItIsStillThere(t *testing.T) {
	var n kube.Namespace
	n.Metadata.Annotations = map[string]string{kube.CleanSinceNote: "2026-01-01T12:00:00Z"}
	now := "2026-01-01T12:00:05Z"
	for want, c := range map[string]struct {
		created    string
		deleted    *string
		finalizers []string
	}{
		"pod web is still ending": {"2026-01-01T11:00:00Z", &now, nil},
		"pod web is still there":  {"2026-01-01T11:00:00Z", nil, []string{"example.com/hold"}},
		"pod web comes back":      {"2026-01-01T12:00:01Z", nil, nil},
		"pod web has finalizer x/y, which a cluster admin takes off": {"2026-01-01T12:00:01Z", &now, []string{"x/y"}},
	} {
		o := Object{Kind: "Pod"}
		o.Metadata.Name, o.Metadata.CreationTimestamp, o.Metadata.DeletionTimestamp, o.Metadata.Finalizers = "web", c.created, c.deleted, c.finalizers
		if got := describe(n, []Object{o}); got != want {
			t.Errorf("want %q, got %q", want, got)
		}
	}
}

// Catches: a binding under the name of the server's that gives somebody else admin, or the server more, taken for its
// own, so that the environment counts as clean; or deleted by the server, which takes its own rights.
func TestABindingUnderTheNameOfTheServers(t *testing.T) {
	stranger := reference{Kind: "ServiceAccount", Name: "mine", Namespace: "elsewhere"}
	admin := reference{APIGroup: serverRole.APIGroup, Kind: "ClusterRole", Name: "admin"}
	for name, forge := range map[string]func(*thing){
		"one more subject": func(b *thing) { b.Subjects = append(b.Subjects, stranger) },
		"another subject":  func(b *thing) { b.Subjects = []reference{stranger} },
		"another role":     func(b *thing) { b.RoleRef = &admin },
	} {
		s := lived()
		forge(&s.Things[s.find("RoleBinding", "ploceus-server")])
		k, state, set := cluster(t, s)
		_ = passes(k, state, 3) // before anything is named for taking long
		got := state()
		left := got.Namespace.Metadata.Annotations[kube.LeftNote]
		if labels(got)[kube.ClosedLabel] != kube.Cleaning || got.find("RoleBinding", "ploceus-server") < 0 || got.find("Pod", "bare") >= 0 ||
			!strings.Contains(left, "kubectl -n alpha delete rolebinding ploceus-server --ignore-not-found && kubectl -n alpha create rolebinding ploceus-server ") {
			t.Errorf("%s: %v %v %q", name, labels(got), present(got), left)
		}
		if why, err := Unfinished(k, namespace(got)); err != nil || why != left {
			t.Errorf("%s, opening: %q %v", name, why, err)
		}
		set(func(s *fake) { s.Things[s.find("RoleBinding", "ploceus-server")] = theirs() })
		if err := passes(k, state, 6); err != nil || labels(state())[kube.ClosedLabel] != kube.Clean || state().Namespace.Metadata.Annotations[kube.LeftNote] != "" {
			t.Errorf("%s, repaired: %v %v", name, err, state().Namespace.Metadata.Annotations)
		}
	}
}

// Catches: a template whose binding of the server the clean-up no longer knows, which then no environment gets past.
func TestTheTemplateMakesTheServersBinding(t *testing.T) {
	raw, err := os.ReadFile("../lifetime/env.yaml.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		if strings.Contains(doc, "kind: RoleBinding") && strings.Contains(doc, "name: ploceus-server,") {
			var o Object
			if err := yaml.Unmarshal([]byte(strings.ReplaceAll(doc, "{{.NS}}", "alpha")), &o); err != nil || !serversOwn(o) {
				t.Errorf("%v %+v", err, o)
			}
			return
		}
	}
	t.Error("the template has no binding of the server")
}
