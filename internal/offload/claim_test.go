package offload

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

var shopShort = shortRepo("shop")

func shopClaim(n string) string { return "exec-" + shopShort + "-" + n }

// aClaim is a volume claim with the label of the repository "shop" and, with an owner, that UID as its owner.
func aClaim(name, owner string) map[string]any {
	meta := map[string]any{"name": name, "labels": map[string]any{kube.RunLabel: shopShort}}
	if owner != "" {
		meta["ownerReferences"] = []any{map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "name": kube.ReposState, "uid": owner}}
	}
	return map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": meta}
}

func reposUID(c *kubetest.Cluster) string { return c.ConfigMap(envNS, kube.ReposState).UID }

func claimNames(t *testing.T) []string {
	t.Helper()
	var l struct{ Items []claim }
	if err := env().Get(&l, "persistentvolumeclaims"); err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, c := range l.Items {
		names = append(names, c.Metadata.Name)
	}
	return names
}

// mounted is the claim that the one Job names, empty when it names none.
func mounted(t *testing.T) string {
	t.Helper()
	name, _ := onlyJob(t)
	var job struct {
		Spec struct {
			Template struct {
				Spec struct {
					Volumes []struct {
						PersistentVolumeClaim *struct{ ClaimName string }
					}
				}
			}
		}
	}
	if err := env().Get(&job, "job", name); err != nil {
		t.Fatal(err)
	}
	for _, v := range job.Spec.Template.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			return v.PersistentVolumeClaim.ClaimName
		}
	}
	return ""
}

// ran starts a run of "shop" and gives the claim of its Job and what was said. The Job is gone afterwards, as one that
// ended long ago.
func ran(t *testing.T, c *kubetest.Cluster) (string, heard) {
	t.Helper()
	getsReady(t, c)
	var lines heard
	if _, err := start(t, context.Background(), aStart("shop"), &lines); err != nil {
		t.Fatal(err)
	}
	c.Before(nil)
	claimed := mounted(t)
	c.Jobs(envNS)
	return claimed, lines
}

// Catches: a new volume for every run, and one that a clean-up doesn't take along.
func TestTheRunsOfARepositoryShareAVolume(t *testing.T) {
	c := aCluster(t)
	first, _ := ran(t, c)
	second, lines := ran(t, c)
	if first != shopClaim("1") || second != first || !slices.Equal(claimNames(t), []string{first}) || len(lines) != 0 {
		t.Errorf("claims %q and %q of %v, said %q", first, second, claimNames(t), lines)
	}
	var made struct {
		Metadata struct {
			Labels          map[string]string
			OwnerReferences []map[string]any
		}
		Spec map[string]any
	}
	if err := env().Get(&made, "persistentvolumeclaim", first); err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(made)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"Metadata":{"Labels":{"` + kube.RunLabel + `":"` + shopShort + `"},"OwnerReferences":[{"apiVersion":"v1","kind":"ConfigMap","name":"ploceus-repos","uid":"` + reposUID(c) + `"}]},` +
		`"Spec":{"accessModes":["ReadWriteOnce"],"resources":{"requests":{"storage":"10Gi"}}}}`
	if string(got) != want {
		t.Errorf("made %s", got)
	}
}

// Catches: a volume of before a clean-up that is used again, or that a start takes away itself.
func TestAVolumeOfBeforeACleanUpIsNotUsed(t *testing.T) {
	c := aCluster(t)
	first, _ := ran(t, c)
	// Made anew, and the cluster hasn't collected what the one of before owned.
	c.Put(envNS, kube.ReposState, nil)
	second, _ := ran(t, c)
	if second != shopClaim("2") || !slices.Equal(claimNames(t), []string{first, second}) {
		t.Errorf("claims %q and %q, there %v", first, second, claimNames(t))
	}
}

// Catches: a volume that somebody else left there, mounted or deleted, and a number or a name of one that stops a start.
func TestAPlantedVolumeIsNotUsed(t *testing.T) {
	for name, c := range map[string]struct {
		planted map[string]any
		want    string
	}{
		"another owner":         {aClaim(shopClaim("7"), "somebody"), shopClaim("8")},
		"no owner":              {aClaim(shopClaim("7"), ""), shopClaim("8")},
		"a name without number": {aClaim("exec-"+shopShort+"-x", "somebody"), shopClaim("1")},
	} {
		cluster := aCluster(t)
		cluster.Claims(envNS, c.planted)
		planted := c.planted["metadata"].(map[string]any)["name"].(string)
		got, _ := ran(t, cluster)
		if got != c.want || !slices.Contains(claimNames(t), planted) {
			t.Errorf("%s: uses %q, there %v", name, got, claimNames(t))
		}
	}
}

// Catches: a volume with the right owner that is taken for one of the repository without its label.
func TestAVolumeWithoutTheLabelIsNotUsed(t *testing.T) {
	c := aCluster(t)
	unlabelled := aClaim(shopClaim("1"), reposUID(c))
	delete(unlabelled["metadata"].(map[string]any), "labels")
	c.Claims(envNS, unlabelled)
	if got, _ := ran(t, c); got != shopClaim("2") || !slices.Contains(claimNames(t), shopClaim("1")) {
		t.Errorf("uses %q, there %v", got, claimNames(t))
	}
}

// Catches: a planted number so large that the next one wraps, after which no later run finds or makes its volume.
func TestAPlantedNumberStopsNoLaterRun(t *testing.T) {
	c := aCluster(t)
	c.Claims(envNS, aClaim(shopClaim("9223372036854775807"), "somebody"))
	first, _ := ran(t, c)
	second, _ := ran(t, c)
	if first != shopClaim("1") || second != first {
		t.Errorf("uses %q and %q", first, second)
	}
}

// Catches: a volume that is going away, which the pod would wait for in vain.
func TestAVolumeThatIsGoingIsNotUsed(t *testing.T) {
	c := aCluster(t)
	going := aClaim(shopClaim("3"), reposUID(c))
	going["metadata"].(map[string]any)["deletionTimestamp"] = kube.Now()
	c.Claims(envNS, going)
	if got, _ := ran(t, c); got != shopClaim("4") {
		t.Error("uses", got)
	}
}

// Catches: a lower number chosen, numbers compared as text, and old volumes that stay for ever.
func TestTheHighestVolumeIsUsedAndTheOthersGo(t *testing.T) {
	c := aCluster(t)
	c.Claims(envNS, aClaim(shopClaim("1"), reposUID(c)), aClaim(shopClaim("9"), reposUID(c)), aClaim(shopClaim("10"), reposUID(c)), aClaim(shopClaim("11"), "somebody"))
	got, lines := ran(t, c)
	if got != shopClaim("10") || !slices.Equal(claimNames(t), []string{shopClaim("10"), shopClaim("11")}) || len(lines) != 0 {
		t.Errorf("uses %q, there %v, said %q", got, claimNames(t), lines)
	}
	deleted := slices.ContainsFunc(c.Calls(), func(call string) bool {
		return strings.Contains(call, "delete --raw /api/v1/namespaces/"+envNS+"/persistentvolumeclaims/"+shopClaim("9"))
	})
	if !deleted {
		t.Error(c.Calls())
	}
}

// Catches: a volume deleted although another one has its name by now.
func TestAnOldVolumeIsDeletedOnlyWhileItIsTheOneThatWasRead(t *testing.T) {
	c := aCluster(t)
	c.Claims(envNS, aClaim(shopClaim("1"), reposUID(c)), aClaim(shopClaim("2"), reposUID(c)))
	ready := readyHook(t, c)
	c.Before(func(args string) string {
		if strings.Contains(args, "delete --raw") && strings.Contains(args, "persistentvolumeclaims") {
			other := aClaim(shopClaim("1"), "somebody")
			other["metadata"].(map[string]any)["uid"] = "another"
			c.Claims(envNS, other, aClaim(shopClaim("2"), reposUID(c)))
			return ""
		}
		return ready(args)
	})
	var lines heard
	if _, err := start(t, context.Background(), aStart("shop"), &lines); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(claimNames(t), []string{shopClaim("1"), shopClaim("2")}) {
		t.Error("there", claimNames(t))
	}
	if len(lines) != 1 || !strings.Contains(lines[0], shopClaim("1")) || !strings.Contains(lines[0], "couldn't be deleted") {
		t.Errorf("said %q", lines)
	}
}

// Catches: a start that takes the volume away before it knows that it goes on.
func TestAStartThatGivesWayLeavesTheVolumes(t *testing.T) {
	c := aCluster(t)
	c.Claims(envNS, aClaim(shopClaim("1"), reposUID(c)), aClaim(shopClaim("2"), reposUID(c)))
	c.After(func(args string) string {
		if strings.Contains(args, "create -f - -o json") {
			c.After(nil)
			all := jobs(t)
			c.Jobs(envNS, all[0], map[string]any{"metadata": map[string]any{"name": "other", "labels": map[string]any{kube.RunLabel: shopShort},
				"annotations": map[string]any{kube.RunRepoKey: "shop"}}, "spec": map[string]any{"suspend": true}})
		}
		return ""
	})
	var lines heard
	if _, err := start(t, context.Background(), aStart("shop"), &lines); err == nil || !strings.Contains(err.Error(), "has a run already") {
		t.Fatal(err)
	}
	if !slices.Equal(claimNames(t), []string{shopClaim("1"), shopClaim("2")}) {
		t.Error("there", claimNames(t))
	}
}

// Catches: a second volume when another start made one first.
func TestAVolumeThatAnotherStartMadeIsTaken(t *testing.T) {
	c := aCluster(t)
	ready := readyHook(t, c)
	made := false
	c.Before(func(args string) string {
		if !made && strings.HasSuffix(args, "create -f -") {
			made = true
			c.Claims(envNS, aClaim(shopClaim("1"), reposUID(c)))
		}
		return ready(args)
	})
	var lines heard
	if _, err := start(t, context.Background(), aStart("shop"), &lines); err != nil {
		t.Fatal(err)
	}
	c.Before(nil)
	if !made || mounted(t) != shopClaim("1") || !slices.Equal(claimNames(t), []string{shopClaim("1")}) {
		t.Errorf("made %v, uses %q of %v", made, mounted(t), claimNames(t))
	}
}

// Catches: a Job that waits for ever for a volume that can't be made, and an error that doesn't say what to do.
func TestAVolumeThatCantBeMadeEndsTheStart(t *testing.T) {
	for name, c := range map[string]struct{ refused, want string }{
		"too many": {`Error from server (Forbidden): persistentvolumeclaims "x" is forbidden: exceeded quota: ceiling` + "\nmore", "has all the volumes it may have. Remove one"},
		"no right": {`Error from server (Forbidden): persistentvolumeclaims is forbidden`, "you may not do that in team. Ask"},
		"closed":   {`admission: ValidatingAdmissionPolicy 'ploceus-closed' denied the request`, kube.ClosedWhy(envNS)},
		"other":    {`the server is busy`, "start again"},
		"taken":    {`Error from server (AlreadyExists): persistentvolumeclaims "x" already exists`, "start again"},
	} {
		cluster := aCluster(t)
		asked := 0
		cluster.Before(func(args string) string {
			if strings.HasSuffix(args, "create -f -") {
				asked++
				return c.refused
			}
			return ""
		})
		var lines heard
		_, err := start(t, context.Background(), aStart("shop"), &lines)
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "\n") {
			t.Errorf("%s: %v", name, err)
		}
		if want := map[string]int{"taken": 5}[name]; want == 0 && asked != 1 || want != 0 && asked != want {
			t.Errorf("%s: asked %d times", name, asked)
		}
		cluster.Before(nil)
		if got := jobs(t); len(got) != 0 {
			t.Errorf("%s: %d Jobs", name, len(got))
		}
	}
}

// Catches: a volume asked of a cluster that can't prepare one, and nothing said about it.
func TestAnOlderClusterKeepsNothing(t *testing.T) {
	c := aCluster(t)
	c.Put(kube.SharedNS, kube.RelayState, map[string]string{"image": "ploceus:1", "runs": "2"})
	got, lines := ran(t, c)
	if got != "" || !slices.Equal(lines, heard{"this cluster keeps nothing between two runs yet, no caches either: upgrade Ploceus there"}) {
		t.Errorf("claim %q, said %q", got, lines)
	}
	for _, call := range c.Calls() {
		if strings.Contains(call, "persistentvolumeclaim") || strings.HasSuffix(call, "create -f -") || strings.Contains(call, kube.ReposState) {
			t.Error("asked", call)
		}
	}
}

// Catches: everything sent again at every run, as when preparing the volume takes the chunks of the run before.
func TestTheNextRunSendsNothingThatIsThere(t *testing.T) {
	c, p := sends(t)
	kept := t.TempDir()
	dir := big(t)
	send := func() int {
		t.Helper()
		if err := PrepareVolume(kept, nil); err != nil {
			t.Fatal(err)
		}
		f, _ := folders1(t) // the pod of another run: only the volume is the same
		f.Chunks = filepath.Join(kept, "chunks")
		p.f = f
		before := len(p.received())
		var lines heard
		if err := launch(t, context.Background(), source(t, dir), &lines); err != nil {
			t.Fatal(err)
		}
		c.Jobs(envNS)
		return len(p.received()) - before
	}
	if first := send(); first != 10 {
		t.Fatal("the first run sent", first)
	}
	if second := send(); second != 0 {
		t.Error("the second run sent", second)
	}
}
