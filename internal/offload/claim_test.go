package offload

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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

// readsJobs says whether a call reads the Jobs of the runs, which the counts do.
func readsJobs(call string) bool { return strings.Contains(call, "json jobs -l "+kube.RunLabel) }

// Catches: --fresh taking the volume that is there, deleting it before the second count, or another one by its name.
func TestAFreshStartTakesAnEmptyVolume(t *testing.T) {
	c := aCluster(t)
	c.Claims(envNS, aClaim(shopClaim("1"), reposUID(c)), aClaim(shopClaim("7"), "somebody"))
	var deleted []string // the calls up to the deletion of claim 1
	ready := readyHook(t, c)
	c.Before(func(args string) string {
		if strings.Contains(args, "delete --raw") && strings.Contains(args, "persistentvolumeclaims/"+shopClaim("1")) {
			deleted = c.Calls()
		}
		return ready(args)
	})
	s := aStart("shop")
	s.Fresh = true
	var lines heard
	if _, err := start(t, context.Background(), s, &lines); err != nil {
		t.Fatal(err)
	}
	c.Before(nil)
	counts := 0
	for _, call := range deleted {
		if readsJobs(call) {
			counts++
		}
	}
	if mounted(t) != shopClaim("8") || !slices.Equal(claimNames(t), []string{shopClaim("7"), shopClaim("8")}) {
		t.Errorf("uses %q, there %v", mounted(t), claimNames(t))
	}
	if counts != 2 {
		t.Errorf("deleted after %d reads of the Jobs", counts)
	}
	want := heard{"starts with an empty volume; the one before, " + shopClaim("1") + ", goes"}
	if !slices.Equal(lines, want) {
		t.Errorf("said %q", lines)
	}
}

// Catches: a line about a volume that goes where there was none.
func TestAFirstRunWithFreshSaysNothing(t *testing.T) {
	c := aCluster(t)
	getsReady(t, c)
	s := aStart("shop")
	s.Fresh = true
	var lines heard
	if _, err := start(t, context.Background(), s, &lines); err != nil {
		t.Fatal(err)
	}
	c.Before(nil)
	if mounted(t) != shopClaim("1") || len(lines) != 0 {
		t.Errorf("uses %q, said %q", mounted(t), lines)
	}
}

// Catches: a volume made or taken away by a start that has no room, and one taken away by a start that gives way.
func TestAFreshStartTakesNothingBeforeItGoesOn(t *testing.T) {
	c := aCluster(t)
	c.Claims(envNS, aClaim(shopClaim("1"), reposUID(c)))
	aRun(t, c, "busy", "shop", "running")
	s := aStart("shop")
	s.Fresh = true
	var lines heard
	if _, err := start(t, context.Background(), s, &lines); err == nil || !strings.Contains(err.Error(), "has a run already") {
		t.Fatal(err)
	}
	if !slices.Equal(claimNames(t), []string{shopClaim("1")}) {
		t.Error("without room, there", claimNames(t))
	}

	c = aCluster(t)
	c.Claims(envNS, aClaim(shopClaim("1"), reposUID(c)))
	c.After(func(args string) string {
		if strings.Contains(args, "create -f - -o json") {
			c.After(nil)
			all := jobs(t)
			c.Jobs(envNS, all[0], map[string]any{"metadata": map[string]any{"name": "other", "labels": map[string]any{kube.RunLabel: shopShort},
				"annotations": map[string]any{kube.RunRepoKey: "shop"}}, "spec": map[string]any{"suspend": true}})
		}
		return ""
	})
	lines = nil
	if _, err := start(t, context.Background(), s, &lines); err == nil || !strings.Contains(err.Error(), "has a run already") {
		t.Fatal(err)
	}
	if !slices.Equal(claimNames(t), []string{shopClaim("1")}) || len(lines) != 0 {
		t.Errorf("giving way, there %v, said %q", claimNames(t), lines)
	}
}

// Catches: a second new volume when the name of the Job is taken at the first try.
func TestAFreshStartMakesOneVolume(t *testing.T) {
	c := aCluster(t)
	c.Claims(envNS, aClaim(shopClaim("1"), reposUID(c)))
	ready := readyHook(t, c)
	taken := false
	c.Before(func(args string) string {
		if !taken && strings.Contains(args, "create -f - -o json") {
			taken = true
			return `Error from server (AlreadyExists): jobs.batch "x" already exists`
		}
		return ready(args)
	})
	s := aStart("shop")
	s.Fresh = true
	var lines heard
	if _, err := start(t, context.Background(), s, &lines); err != nil {
		t.Fatal(err)
	}
	c.Before(nil)
	if !taken || mounted(t) != shopClaim("2") || !slices.Equal(claimNames(t), []string{shopClaim("2")}) {
		t.Errorf("taken %v, uses %q of %v", taken, mounted(t), claimNames(t))
	}
}

// Catches: a fresh start that deletes by name alone, and so a claim that has that name by now.
func TestAFreshStartDeletesOnlyTheVolumeThatWasRead(t *testing.T) {
	c := aCluster(t)
	c.Claims(envNS, aClaim(shopClaim("1"), reposUID(c)))
	ready := readyHook(t, c)
	c.Before(func(args string) string {
		if strings.Contains(args, "delete --raw") && strings.Contains(args, "persistentvolumeclaims/") {
			other := aClaim(shopClaim("1"), "somebody")
			other["metadata"].(map[string]any)["uid"] = "another"
			c.Claims(envNS, other, aClaim(shopClaim("2"), reposUID(c)))
		}
		return ready(args)
	})
	s := aStart("shop")
	s.Fresh = true
	var lines heard
	if _, err := start(t, context.Background(), s, &lines); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(claimNames(t), []string{shopClaim("1"), shopClaim("2")}) {
		t.Error("there", claimNames(t))
	}
}

// ofSize is a claim of the repository "shop" that asks for size.
func ofSize(name, owner, size string) map[string]any {
	c := aClaim(name, owner)
	c["spec"] = map[string]any{"resources": map[string]any{"requests": map[string]any{"storage": size}}}
	return c
}

// Catches: a size that doesn't reach the claim, another size kept in silence, the same size written otherwise taken for
// another, and a line about a size that nobody asked for.
func TestTheSizeOfTheVolume(t *testing.T) {
	for name, row := range map[string]struct {
		there, asked, want string
		fresh              bool
		says               heard
	}{
		"the default":       {"", "", "10Gi", false, nil},
		"asked":             {"", "20Gi", "20Gi", false, nil},
		"another":           {"10Gi", "20Gi", "10Gi", false, heard{"the volume of this repository is 10Gi; --fresh makes a new one of 20Gi"}},
		"written otherwise": {"10Gi", "10240Mi", "10Gi", false, nil},
		"not asked":         {"20Gi", "", "20Gi", false, nil},
		"fresh":             {"10Gi", "20Gi", "20Gi", true, heard{"starts with an empty volume; the one before, " + shopClaim("1") + ", goes"}},
		"fresh, no size":    {"20Gi", "", "10Gi", true, heard{"starts with an empty volume; the one before, " + shopClaim("1") + ", goes"}},
	} {
		t.Run(name, func(t *testing.T) {
			c := aCluster(t)
			if row.there != "" {
				c.Claims(envNS, ofSize(shopClaim("1"), reposUID(c), row.there))
			}
			getsReady(t, c)
			s := aStart("shop")
			s.Fresh, s.CacheSize = row.fresh, row.asked
			var lines heard
			if _, err := start(t, context.Background(), s, &lines); err != nil {
				t.Fatal(err)
			}
			c.Before(nil)
			var used claim
			if err := env().Get(&used, "persistentvolumeclaim", mounted(t)); err != nil {
				t.Fatal(err)
			}
			if got := used.Spec.Resources.Requests.Storage; got != row.want || !slices.Equal(lines, row.says) {
				t.Errorf("of %q, said %q", got, lines)
			}
		})
	}
}

// Catches: --fresh or a size doing something on a cluster that keeps no volume.
func TestAnOlderClusterHasNoVolumeToReplace(t *testing.T) {
	c := aCluster(t)
	c.Put(kube.SharedNS, kube.RelayState, map[string]string{"image": "ploceus:1", "runs": "2"})
	getsReady(t, c)
	s := aStart("shop")
	s.Fresh, s.CacheSize = true, "20Gi"
	var lines heard
	if _, err := start(t, context.Background(), s, &lines); err != nil {
		t.Fatal(err)
	}
	c.Before(nil)
	if mounted(t) != "" || len(claimNames(t)) != 0 || len(lines) != 1 || !strings.Contains(lines[0], "keeps nothing") {
		t.Errorf("uses %q of %v, said %q", mounted(t), claimNames(t), lines)
	}
}

// Catches: a fresh start that ends before its run has its place and leaves its empty volume, which the next start would
// take, deleting the one with the caches.
func TestAFreshStartThatEndsTakesNothingFromTheNextOne(t *testing.T) {
	refusedJob := func(c *kubetest.Cluster, _ func()) {
		c.Before(func(args string) string {
			if strings.Contains(args, "create -f - -o json") {
				return `Error from server (Forbidden): jobs.batch "x" is forbidden: exceeded quota: ceiling`
			}
			return ""
		})
	}
	for name, row := range map[string]func(c *kubetest.Cluster, stop func()){
		"the Job is refused": refusedJob,
		"another start was first": func(c *kubetest.Cluster, _ func()) {
			first := true
			c.Before(func(args string) string {
				if first && strings.Contains(args, "create -f - -o json") {
					first = false
					aRun(t, c, "other", "shop", "queued")
					return `Error from server (AlreadyExists): jobs.batch "x" already exists`
				}
				return ""
			})
		},
		"interrupted": func(c *kubetest.Cluster, stop func()) {
			c.After(func(args string) string {
				if strings.HasSuffix(args, "create -f -") {
					stop()
				}
				return ""
			})
		},
		"the answer of the volume is lost": func(c *kubetest.Cluster, _ func()) {
			c.After(func(args string) string {
				if strings.HasSuffix(args, "create -f -") {
					return "the connection to the server was lost"
				}
				return ""
			})
		},
		"an ended run can't be stopped": func(c *kubetest.Cluster, _ func()) {
			aRun(t, c, jobName(shopShort, 7), "shop", "ended")
			c.Before(func(args string) string {
				if strings.Contains(args, "delete --raw") && strings.Contains(args, "/pods/") {
					return "Error from server (Forbidden): no"
				}
				return ""
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := aCluster(t)
			c.Claims(envNS, aClaim(shopClaim("1"), reposUID(c)))
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			row(c, stop)
			s := aStart("shop")
			s.Fresh = true
			var lines heard
			if _, err := start(t, ctx, s, &lines); err == nil {
				t.Fatal("it started")
			}
			c.Before(nil)
			c.After(nil)
			if !slices.Equal(claimNames(t), []string{shopClaim("1")}) {
				t.Error("there", claimNames(t))
			}
		})
	}
}

// Catches: a claim of somebody else that has the name deleted, one that a Job names taken away under its run, and an
// empty volume that stays without a word.
func TestWhatAFreshStartThatEndsLeaves(t *testing.T) {
	const refused = `Error from server (Forbidden): jobs.batch "x" is forbidden`
	for name, row := range map[string]struct {
		before func(c *kubetest.Cluster, args string) string
		says   string
		unmade bool // the new claim was never there
	}{
		"the volume is refused": {before: func(_ *kubetest.Cluster, args string) string {
			if strings.HasSuffix(args, "create -f -") {
				return "the server is busy"
			}
			return ""
		}, unmade: true},
		"another claim of the name": {before: func(c *kubetest.Cluster, args string) string {
			if strings.HasSuffix(args, "create -f -") {
				c.Claims(envNS, aClaim(shopClaim("1"), reposUID(c)), aClaim(shopClaim("2"), "somebody"))
				return "the server is busy"
			}
			return ""
		}},
		"a Job names it": {before: func(c *kubetest.Cluster, args string) string {
			if strings.Contains(args, "create -f - -o json") {
				c.Jobs(envNS, map[string]any{"metadata": map[string]any{"name": "other", "labels": map[string]any{kube.RunLabel: shopShort}},
					"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"volumes": []any{
						map[string]any{"name": "kept", "persistentVolumeClaim": map[string]any{"claimName": shopClaim("2")}}}}}}})
				return refused
			}
			return ""
		}},
		"it can't be deleted": {before: func(c *kubetest.Cluster, args string) string {
			if strings.Contains(args, "create -f - -o json") {
				return refused
			}
			if strings.Contains(args, "delete --raw") && strings.Contains(args, "persistentvolumeclaims") {
				return "the server is busy"
			}
			return ""
		}, says: "the new, empty volume " + shopClaim("2") + " couldn't be taken away (kubectl delete: the server is busy), so the next run may start with it and remove the one before, " +
			shopClaim("1") + ", with its caches; to keep those: kubectl -n "},
	} {
		t.Run(name, func(t *testing.T) {
			c := aCluster(t)
			c.Claims(envNS, aClaim(shopClaim("1"), reposUID(c)))
			c.Before(func(args string) string { return row.before(c, args) })
			s := aStart("shop")
			s.Fresh = true
			var lines heard
			_, err := start(t, context.Background(), s, &lines)
			c.Before(nil)
			if err == nil || !strings.Contains(err.Error(), row.says) || row.says == "" && strings.Contains(err.Error(), "empty volume") {
				t.Error(err)
			}
			want := []string{shopClaim("1"), shopClaim("2")}
			if row.unmade {
				want = want[:1]
			}
			if !slices.Equal(claimNames(t), want) {
				t.Error("there", claimNames(t))
			}
		})
	}
}

// Catches: an interrupt that ends the call that makes the volume, which the cluster then makes after the start is over.
func TestAFreshStartWaitsForTheVolumeThatItAsked(t *testing.T) {
	c := aCluster(t)
	c.Claims(envNS, aClaim(shopClaim("1"), reposUID(c)))
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	made := make(chan struct{})
	c.Before(func(args string) string {
		if strings.HasSuffix(args, "create -f -") {
			stop()
			time.Sleep(2 * time.Second) // the cluster is slow
		}
		return ""
	})
	c.After(func(args string) string {
		if strings.HasSuffix(args, "create -f -") {
			close(made)
		}
		return ""
	})
	s := aStart("shop")
	s.Fresh = true
	var lines heard
	if _, err := start(t, ctx, s, &lines); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	select {
	case <-made:
	case <-time.After(30 * time.Second):
		t.Fatal("no volume was asked for")
	}
	if !slices.Equal(claimNames(t), []string{shopClaim("1")}) {
		t.Error("there", claimNames(t))
	}
}
