package clean

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// thing is an object of the fake cluster.
type thing struct {
	APIVersion string         `json:"apiVersion"`
	Kind       string         `json:"kind"`
	Metadata   meta           `json:"metadata"`
	Data       map[string]any `json:"data,omitempty"`
	RoleRef    *reference     `json:"roleRef,omitempty"`
	Subjects   []reference    `json:"subjects,omitempty"`
}

type meta struct {
	Name              string            `json:"name"`
	UID               string            `json:"uid,omitempty"`
	ResourceVersion   string            `json:"resourceVersion,omitempty"`
	CreationTimestamp string            `json:"creationTimestamp,omitempty"`
	DeletionTimestamp string            `json:"deletionTimestamp,omitempty"`
	Finalizers        []string          `json:"finalizers,omitempty"`
	Labels            map[string]string `json:"labels,omitempty"`
	Annotations       map[string]string `json:"annotations,omitempty"`
}

// state is the fake cluster: the environment alpha and what is in it.
type fake struct {
	Namespace thing
	Things    []thing
	NoSecrets bool     // External Secrets isn't installed
	Unfenced  bool     // the policy doesn't see the label yet
	Returns   []string // what a controller makes again as soon as it is deleted, as Kind/name
	Broken    string   // a call with this in it fails
	Unbound   bool     // the server has no RoleBinding there
	FailAt    int      // the call with this number fails, once
	Also      []thing  // other environments, listed before alpha
	People    []thing  // the ConfigMaps of the people
	Calls     []string
}

var kinds = map[string]string{"deployments": "Deployment", "statefulsets": "StatefulSet", "daemonsets": "DaemonSet", "replicasets": "ReplicaSet",
	"replicationcontrollers": "ReplicationController", "cronjobs": "CronJob", "jobs": "Job", "pods": "Pod", "externalsecrets": "ExternalSecret",
	"pushsecrets": "PushSecret", "rolebindings": "RoleBinding", "serviceaccounts": "ServiceAccount", "serviceaccount": "ServiceAccount",
	"configmaps": "ConfigMap", "configmap": "ConfigMap"}

// The test binary is the kubectl of these tests. It says what the real one says.
func TestMain(m *testing.M) {
	if file := os.Getenv("CLEAN_FAKE"); file != "" {
		kubetest.EndsWithin(2 * time.Minute)
		if err := kubectl(file, os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(kubetest.Run(m))
}

func read(file string) (s fake) {
	raw, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(raw, &s)
	}
	if err != nil {
		panic(err)
	}
	return s
}

func save(file string, s fake) {
	raw, err := json.Marshal(s)
	if err == nil {
		err = os.WriteFile(file, raw, 0o600)
	}
	if err != nil {
		panic(err)
	}
}

func (s *fake) find(kind, name string) int {
	return slices.IndexFunc(s.Things, func(t thing) bool { return t.Kind == kind && t.Metadata.Name == name })
}

func kubectl(file string, args []string) error {
	// Asked beside the people: before the file is read, which this fake writes back at every other call.
	if strings.Contains(strings.Join(args, " "), "get -o json configmap ploceus-defaults") {
		return errors.New(`Error from server (NotFound): configmaps "ploceus-defaults" not found`)
	}
	s := read(file)
	args = slices.DeleteFunc(args, func(a string) bool { return strings.HasPrefix(a, "--request-timeout") })
	if len(args) > 1 && args[0] == "-n" {
		args = args[2:]
	}
	line := strings.Join(args, " ")
	s.Calls = append(s.Calls, line)
	defer func() { save(file, s) }()
	if len(s.Calls) == s.FailAt || s.Broken != "" && strings.Contains(line, s.Broken) {
		return errors.New("Unable to connect to the server")
	}
	// Without the binding nothing inside is allowed, and that is said before any policy is asked. A create says it without
	// the reason in brackets.
	if s.Unbound && !strings.Contains(line, " namespace") {
		if args[0] == "create" {
			return errors.New(`error: failed to create configmap: configmaps is forbidden: User "system:serviceaccount:ploceus-system:server" cannot create resource "configmaps" in API group "" in the namespace "alpha"`)
		}
		return errors.New(`Error from server (Forbidden): serviceaccounts "default" is forbidden`)
	}
	switch {
	case strings.HasPrefix(line, "get -o json namespaces "):
		return say(map[string]any{"items": append(slices.Clone(s.Also), s.Namespace)})
	case strings.HasPrefix(line, "get -o json configmaps -l ploceus.dev/people"):
		return say(map[string]any{"items": s.People})
	case strings.HasPrefix(line, "get -o json namespace "):
		return say(s.Namespace)
	case line == "create configmap ploceus-fence --dry-run=server":
		if !s.Unfenced {
			return errors.New(`Error from server (Invalid): configmaps "ploceus-fence" is forbidden: ValidatingAdmissionPolicy 'ploceus-closed' with binding 'ploceus-closed' denied request`)
		}
		return nil
	case args[0] == "create" && args[1] == "configmap":
		return s.create(args[2], args[3:])
	case strings.HasPrefix(line, "patch namespace "):
		return s.patch(args[len(args)-1])
	case strings.HasPrefix(line, "delete --raw "):
		return s.delete(args[2], len(args) > 3)
	case strings.HasPrefix(line, "delete jobs ") || strings.HasPrefix(line, "delete serviceaccounts "):
		return nil // those of ploceus-builds
	case strings.HasPrefix(line, "get -o json ") && len(args) == 4:
		return s.list(strings.Split(args[3], ","))
	case strings.HasPrefix(line, "get -o json ") && len(args) == 5:
		if i := s.find(kinds[args[3]], args[4]); i >= 0 {
			return say(s.Things[i])
		}
		return fmt.Errorf("Error from server (NotFound): %ss %q not found", args[3], args[4])
	}
	return errors.New("unknown command: " + line)
}

func say(v any) error { return json.NewEncoder(os.Stdout).Encode(v) }

func (s *fake) list(plurals []string) error {
	found := []thing{}
	for _, plural := range plurals {
		if s.NoSecrets && (plural == "externalsecrets" || plural == "pushsecrets") {
			return fmt.Errorf("error: the server doesn't have a resource type %q", plural)
		}
		for _, t := range s.Things {
			if t.Kind == kinds[plural] {
				found = append(found, t)
			}
		}
	}
	return say(map[string]any{"items": found})
}

func (s *fake) create(name string, literals []string) error {
	if s.find("ConfigMap", name) >= 0 {
		return fmt.Errorf("error: failed to create configmap: configmaps %q already exists", name)
	}
	data := map[string]any{}
	for _, l := range literals {
		key, value, _ := strings.Cut(strings.TrimPrefix(l, "--from-literal="), "=")
		data[key] = value
	}
	s.Things = append(s.Things, thing{APIVersion: "v1", Kind: "ConfigMap", Metadata: meta{Name: name, UID: "new-" + name}, Data: data})
	return nil
}

func (s *fake) patch(text string) error {
	var change struct {
		Metadata struct {
			ResourceVersion     string
			Labels, Annotations map[string]*string
		}
	}
	var whole map[string]map[string]any
	if err := errors.Join(json.Unmarshal([]byte(text), &change), json.Unmarshal([]byte(text), &whole)); err != nil {
		return err
	}
	if change.Metadata.ResourceVersion != s.Namespace.Metadata.ResourceVersion {
		return errors.New("Error from server (Conflict): the object has been modified")
	}
	for name, target := range map[string]*map[string]string{"labels": &s.Namespace.Metadata.Labels, "annotations": &s.Namespace.Metadata.Annotations} {
		if value, named := whole["metadata"][name]; named && value == nil {
			*target = nil // as a merge patch does with null
		}
	}
	for target, changes := range map[*map[string]string]map[string]*string{&s.Namespace.Metadata.Labels: change.Metadata.Labels, &s.Namespace.Metadata.Annotations: change.Metadata.Annotations} {
		for key, value := range changes {
			if *target == nil {
				*target = map[string]string{}
			}
			if value == nil {
				delete(*target, key)
			} else {
				(*target)[key] = *value
			}
		}
	}
	n, _ := strconv.Atoi(change.Metadata.ResourceVersion)
	s.Namespace.Metadata.ResourceVersion = strconv.Itoa(n + 1)
	return nil
}

func (s *fake) delete(address string, options bool) error {
	parts := strings.Split(address, "/")
	plural, name := parts[len(parts)-2], parts[len(parts)-1]
	var o struct {
		Preconditions struct{ UID string }
	}
	if options {
		raw, err := io.ReadAll(os.Stdin)
		if err == nil {
			err = json.Unmarshal(raw, &o)
		}
		if err != nil {
			return err
		}
		s.Calls[len(s.Calls)-1] += " " + string(raw)
	}
	i := s.find(kinds[plural], name)
	if i < 0 {
		return fmt.Errorf("Error from server (NotFound): %s %q not found", plural, name)
	}
	t := s.Things[i]
	if options && o.Preconditions.UID != t.Metadata.UID {
		return errors.New("Error from server (Conflict): the UID in the precondition doesn't match")
	}
	if len(t.Metadata.Finalizers) > 0 {
		s.Things[i].Metadata.DeletionTimestamp = "2026-01-01T00:00:00Z"
		return say(s.Things[i])
	}
	s.Things = slices.Delete(s.Things, i, i+1)
	if slices.Contains(s.Returns, t.Kind+"/"+name) {
		t.Metadata.UID += "+"
		t.Metadata.CreationTimestamp = time.Now().UTC().Format(time.RFC3339)
		s.Things = append(s.Things, t)
	}
	return say(map[string]any{"kind": "Status", "status": "Success"})
}

func object(apiVersion, kind, name string, data ...string) thing {
	t := thing{APIVersion: apiVersion, Kind: kind, Metadata: meta{Name: name, UID: "uid-" + name}}
	if len(data) > 0 {
		t.Data = map[string]any{data[0]: data[1]}
	}
	return t
}

// theirs is the binding of the server as the template makes it.
func theirs() thing {
	b := object("rbac.authorization.k8s.io/v1", "RoleBinding", "ploceus-server")
	b.RoleRef, b.Subjects = &reference{APIGroup: serverRole.APIGroup, Kind: serverRole.Kind, Name: serverRole.Name}, []reference{serverAccount}
	return b
}

// lived is an environment in which everything runs that a clean-up takes away, with the records of a deploy.
func lived() fake {
	var s fake
	s.Namespace = thing{APIVersion: "v1", Kind: "Namespace", Metadata: meta{Name: "alpha", UID: "ns", ResourceVersion: "1",
		Labels:      map[string]string{kube.EnvLabel: "true", kube.ClosedLabel: kube.Cleaning},
		Annotations: map[string]string{kube.CleanSinceNote: time.Now().UTC().Format(time.RFC3339)}}}
	s.Things = []thing{
		object("apps/v1", "Deployment", "web"), object("apps/v1", "StatefulSet", "db"), object("apps/v1", "DaemonSet", "agent"),
		object("apps/v1", "ReplicaSet", "web-1"), object("v1", "ReplicationController", "old"), object("batch/v1", "CronJob", "nightly"),
		object("batch/v1", "Job", "once"), object("v1", "Pod", "bare"),
		object("external-secrets.io/v1", "ExternalSecret", "ploceus-variables"), object("external-secrets.io/v1alpha1", "PushSecret", "out"),
		theirs(), object("rbac.authorization.k8s.io/v1", "RoleBinding", "developer"),
		object("rbac.authorization.k8s.io/v1", "RoleBinding", "mine"),
		object("v1", "ServiceAccount", "default"), object("v1", "ServiceAccount", "admin-of-mine"), object("v1", "ServiceAccount", "developer"),
		object("v1", "ConfigMap", "ploceus-activity", "last", "2001-01-01T00:00:00Z"),
		object("v1", "ConfigMap", "ploceus-repos", "shop", `{}`),
		object("v1", "ConfigMap", "ploceus-infra", kube.InfraKey, `{"chart":"oci://charts/infra","version":"1.2.0","components":["postgres"]}`),
		object("v1", "ConfigMap", "ploceus-leftovers", "shop", `[]`),
		object("v1", "ConfigMap", "ploceus-deploys", "shop", `{}`), object("v1", "ConfigMap", "ploceus-times", "shop", `[]`),
		object("v1", "ConfigMap", "ploceus-infra-lock"),
		object("v1", "ConfigMap", "mine", "a", "b"),
	}
	s.Returns = []string{"ServiceAccount/default"} // Kubernetes does
	return s
}

// cluster puts the fake on the PATH; the functions read and change what it holds.
func cluster(t *testing.T, s fake) (kube.Cluster, func() fake, func(func(*fake))) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "state")
	save(file, s)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(dir, "kubectl")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("CLEAN_FAKE", file)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("PLOCEUS_JOB_IMAGE", "")
	config.Current = config.Config{}
	change := func(f func(*fake)) {
		now := read(file)
		f(&now)
		save(file, now)
	}
	return kube.Cluster{Steady: true, OwnClock: true}, func() fake { return read(file) }, change
}

// passes goes on as the loop does, a minute apart, at most this many times, and says what went wrong last.
func passes(k kube.Cluster, state func() fake, times int) (err error) {
	now := time.Now().UTC()
	for range times {
		n := namespace(state())
		if value := n.Metadata.Labels[kube.ClosedLabel]; value == kube.Clean {
			return nil
		}
		now = now.Add(time.Minute)
		err = pass(k, n, now)
	}
	return err
}

func namespace(s fake) (n kube.Namespace) {
	raw, _ := json.Marshal(s.Namespace)
	if err := json.Unmarshal(raw, &n); err != nil {
		panic(err)
	}
	return n
}

// names are what is in the environment, as Kind/name.
func present(s fake) []string {
	var all []string
	for _, t := range s.Things {
		all = append(all, t.Kind+"/"+t.Metadata.Name)
	}
	slices.Sort(all)
	return all
}

func labels(s fake) map[string]string { return maps.Clone(s.Namespace.Metadata.Labels) }
