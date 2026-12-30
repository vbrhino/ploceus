package clean

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Catches: a note of what to deploy again that goes with the label or comes in another write than it, stays after a
// clean-up without a list, or is left for a new owner or for who didn't ask to deploy.
func TestTheNoteOfARedeployInTheWrites(t *testing.T) {
	list := []kube.Redeploy{{Repo: "shop", Ref: "main", Repository: "https://git.example/team/shop"}, {Repo: "blog", Ref: "v2"}}
	const lines = "shop main https://git.example/team/shop\nblog v2"
	for name, c := range map[string]struct {
		had   bool
		write func(k kube.Cluster, n kube.Namespace) error
		want  any // of the note in the one write; missing: not named
	}{
		"start with a list":    {false, func(k kube.Cluster, n kube.Namespace) error { return Start(k, n, "bob", list) }, lines},
		"start without":        {true, func(k kube.Cluster, n kube.Namespace) error { return Start(k, n, "bob", nil) }, nil},
		"by itself, none":      {false, func(k kube.Cluster, n kube.Namespace) error { return Start(k, n, kube.ByItself, nil) }, "missing"},
		"given":                {true, func(k kube.Cluster, n kube.Namespace) error { return Give(k, n, Holder{Person: ann}, "blue") }, nil},
		"open and deploy":      {true, func(k kube.Cluster, n kube.Namespace) error { return Open(k, n, nil, true) }, "missing"},
		"open without":         {true, func(k kube.Cluster, n kube.Namespace) error { return Open(k, n, nil, false) }, nil},
		"open and taken over":  {true, func(k kube.Cluster, n kube.Namespace) error { return Open(k, n, &Holder{Person: ann}, true) }, nil},
		"again keeps the note": {true, Again, "missing"},
	} {
		s := lived()
		if c.had {
			s.Namespace.Metadata.Annotations[kube.RedeployNote] = lines
		}
		k, state, _ := cluster(t, s)
		if err := c.write(k, namespace(state())); err != nil {
			t.Fatal(name, err)
		}
		patched := slices.DeleteFunc(state().Calls, func(call string) bool { return !strings.HasPrefix(call, "patch namespace") })
		var p struct {
			Metadata struct{ Labels, Annotations map[string]any }
		}
		if err := json.Unmarshal([]byte(patched[0][strings.Index(patched[0], "{"):]), &p); err != nil || len(patched) != 1 {
			t.Fatal(name, patched, err)
		}
		got, named := p.Metadata.Annotations[kube.RedeployNote]
		if !named {
			got = "missing"
		}
		if got != c.want {
			t.Errorf("%s: %v", name, patched[0])
		}
	}
}

// Catches: a line that can't be read deploying something, or taking the others with it.
func TestALineThatCantBeReadIsPassedOver(t *testing.T) {
	var n kube.Namespace
	n.Metadata.Annotations = map[string]string{kube.RedeployNote: "shop main https://git.example/shop\nonly\n-x main\na b c d\n\nblog v2"}
	want := []kube.Redeploy{{Repo: "shop", Ref: "main", Repository: "https://git.example/shop"}, {Repo: "blog", Ref: "v2"}}
	if got := kube.Redeploys(n); !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
}
