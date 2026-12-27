package limits

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// Catches: a standard that reaches no quota; one that stays after the values dropped it; and no answer read as none,
// which takes the limit off every quota.
func TestTheStandardMemoryOfTheValues(t *testing.T) {
	const team = `{"items":[{"metadata":{"name":"team-blue","resourceVersion":"1","labels":{"ploceus.dev/people":"team"}},"data":{}}]}`
	written := `{"metadata":{"name":"ceiling","namespace":"env1","resourceVersion":"7","annotations":{"ploceus.dev/memory":"16Gi"}},"spec":{"hard":{"limits.memory":"16Gi"}}}`
	const patch = `-n env1 patch resourcequota ceiling --type=merge -p `
	for name, c := range map[string]struct {
		values, quota string // values: the answer of kubectl to the question for them
		want          []string
	}{
		"written":   {`echo '{"data":{"team-memory-gi":"16"}}'`, listed("env1"), []string{patch + `{"metadata":{"annotations":{"ploceus.dev/memory":"16Gi"},"resourceVersion":"7"},"spec":{"hard":{"limits.memory":"16Gi"}}}`}},
		"taken off": {`echo '{"data":{}}'`, written, []string{patch + `{"metadata":{"annotations":{"ploceus.dev/memory":null},"resourceVersion":"7"},"spec":{"hard":{"limits.memory":null}}}`}},
		"no object": {`echo 'Error from server (NotFound)' >&2; exit 1`, written, []string{patch + `{"metadata":{"annotations":{"ploceus.dev/memory":null},"resourceVersion":"7"},"spec":{"hard":{"limits.memory":null}}}`}},
		"no answer": {`echo 'the server is away' >&2; exit 1`, written, nil},
		"wrong":     {`echo '{"data":{"team-memory-gi":"2"}}'`, written, nil},
	} {
		dir, patches := fake(t, c.quota, "env1")
		script, err := os.ReadFile(filepath.Join(dir, "kubectl"))
		if err != nil {
			t.Fatal(err)
		}
		cases := fmt.Sprintf("case \"$*\" in\n  *\"configmaps -l ploceus.dev/people\"*) echo '%s';;\n  *\"configmap ploceus-defaults\"*) %s;;", team, c.values)
		put(t, filepath.Join(dir, "kubectl"), strings.Replace(string(script), `case "$*" in`, cases, 1))
		w := &Writer{People: fromCluster{}}
		lines := w.round(kube.Cluster{})
		if got := patches(); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q %q", name, got, lines)
		}
	}
}

type fromCluster struct{}

func (fromCluster) Read() (people.Directory, error) {
	d, err := people.Read(kube.Cluster{})
	if len(d.Teams) != 1 {
		err = errors.Join(err, errors.New("no team"))
	}
	return d, err
}
