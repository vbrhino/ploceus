package wake

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

// Workloads without a memory request look free to the scheduler, so many of them end up on one node. The waker therefore
// remembers the highest memory each container used, and gives containers without a request one at their next start.
const (
	measuredKey = "ploceus.dev/measured-memory" // container -> MiB
	givenKey    = "ploceus.dev/given-requests"  // container -> the request Ploceus wrote; any other value is the owner's

	measureTick    = time.Minute
	measureStep    = 1.1 // a smaller rise is not worth a write
	requestMargin  = 1.2
	smallestMemory = 32 // MiB

	podSuffix = 5 // random characters at the end of the name of a Deployment's pod
)

// decode reads a JSON annotation; one that is missing or damaged counts as empty.
func decode[V any](w kube.Workload, key string) map[string]V {
	found := map[string]V{}
	if json.Unmarshal([]byte(w.Metadata.Annotations[key]), &found) != nil {
		return map[string]V{}
	}
	return found
}

func measured(w kube.Workload) map[string]float64 { return decode[float64](w, measuredKey) }

// ownRequest tells whether the owner of the workload wrote the memory request of this container.
func ownRequest(w kube.Workload, c kube.Container) bool {
	request, set := c.Resources.Requests["memory"]
	given := decode[string](w, givenKey)[c.Name]
	return set && (given == "" || quantity(request) != quantity(given))
}

// expected is the memory one container will take, in MiB. An owner's request that turned out too low doesn't count.
func expected(w kube.Workload, c kube.Container) float64 {
	request, used := quantity(c.Resources.Requests["memory"])/(1<<20), measured(w)[c.Name]
	switch {
	case used > 0 && !ownRequest(w, c):
		return used
	case max(request, used) > 0:
		return max(request, used)
	}
	return unknownStart
}

// requestFor leaves a margin only below a limit of the container itself. Without one the namespace may give the pod a
// limit; what was measured fits that limit, more might not, and then the pod would be refused. The result is always an odd
// number of Ki, rounded down. Nobody writes that by hand, so an owner's request is never taken for ours.
func requestFor(measured, limit float64) string {
	if limit > 0 {
		measured *= requestMargin
	}
	bytes := max(measured, smallestMemory) * (1 << 20)
	if limit >= 2048 {
		bytes = min(bytes, limit)
	}
	return fmt.Sprintf("%dKi", (int64(bytes/1024)-1)|1)
}

// missingRequests returns what Ploceus asks for containers whose owner doesn't say what they need.
func missingRequests(w kube.Workload) (containers []map[string]any, given map[string]string) {
	given = map[string]string{}
	measured := measured(w)
	for _, c := range w.Spec.Template.Spec.Containers {
		if ownRequest(w, c) || measured[c.Name] <= 0 {
			continue
		}
		given[c.Name] = requestFor(measured[c.Name], quantity(c.Resources.Limits["memory"]))
		containers = append(containers, map[string]any{"name": c.Name, "resources": map[string]any{"requests": map[string]string{"memory": given[c.Name]}}})
	}
	return containers, given
}

// startWorkload releases a workload. Missing memory requests go in the same patch, so they don't cause a second rollout.
func startWorkload(k kube.Cluster, w kube.Workload, annotations map[string]any, count int) error {
	containers, given := missingRequests(w)
	if len(containers) == 0 || config.Env("PLOCEUS_MEASURED_REQUESTS", "on") == "off" {
		return k.Annotate(w, annotations, &count)
	}
	record, err := json.Marshal(given)
	if err != nil {
		return err
	}
	with := map[string]any{givenKey: string(record)}
	for key, value := range annotations {
		with[key] = value
	}
	// Strategic, because a merge patch would replace the containers instead of adding to them.
	err = k.Patch(w, "strategic", map[string]any{
		"metadata": map[string]any{"annotations": with, "resourceVersion": w.Metadata.ResourceVersion},
		"spec":     map[string]any{"replicas": count, "template": map[string]any{"spec": map[string]any{"containers": containers}}},
	})
	// A hang is no refusal: the next round sees whether the patch arrived.
	if err == nil || errors.Is(err, kube.ErrChanged) || kube.TimedOut(err) {
		return err
	}
	fmt.Fprintf(os.Stderr, "%s starts without measured requests: %v\n", w.ID(), err)
	return k.Annotate(w, annotations, &count)
}

type podUse struct {
	Metadata struct {
		Name, Namespace string
		Labels          map[string]string
	}
	Containers []struct {
		Name  string
		Usage map[string]string
	}
}

// workload returns the Workload.ID() a pod belongs to, from the labels and the name its controller gave it. That saves the
// right to read pods. Anything that doesn't fit exactly, such as a long name that was cut off, belongs to nothing.
func (p podUse) workload() string {
	m := p.Metadata
	if hash := m.Labels["pod-template-hash"]; hash != "" && len(m.Name) > podSuffix {
		at := len(m.Name) - podSuffix
		if name, ok := strings.CutSuffix(m.Name[:at], "-"+hash+"-"); ok && name != "" && !strings.Contains(m.Name[at:], "-") {
			return m.Namespace + "/Deployment/" + name
		}
	}
	if index := m.Labels["apps.kubernetes.io/pod-index"]; index != "" && m.Labels["statefulset.kubernetes.io/pod-name"] == m.Name {
		if name, ok := strings.CutSuffix(m.Name, "-"+index); ok && name != "" {
			return m.Namespace + "/StatefulSet/" + name
		}
	}
	return ""
}

// highest returns the most memory a pod of each workload uses per container, in whole MiB. It rounds down, to stay within
// the limit the pod has.
func highest(use []podUse) map[string]map[string]float64 {
	peaks := map[string]map[string]float64{}
	for _, p := range use {
		id := p.workload()
		if id == "" {
			continue
		}
		if peaks[id] == nil {
			peaks[id] = map[string]float64{}
		}
		for _, c := range p.Containers {
			if used := quantity(c.Usage["memory"]); used > 0 {
				peaks[id][c.Name] = max(peaks[id][c.Name], math.Floor(used/(1<<20)), 1)
			}
		}
	}
	return peaks
}

// raised merges new peaks into what is remembered, for the containers the workload has now, and tells whether that is
// worth a write.
func raised(w kube.Workload, peaks map[string]float64) (map[string]float64, bool) {
	old, next, worth := measured(w), map[string]float64{}, false
	spec := w.Spec.Template.Spec
	sidecars := slices.DeleteFunc(slices.Clone(spec.InitContainers), func(c kube.Container) bool { return c.RestartPolicy != "Always" })
	for _, c := range slices.Concat(spec.Containers, sidecars) {
		if m := max(old[c.Name], peaks[c.Name]); m > 0 {
			next[c.Name] = m
			worth = worth || m > old[c.Name]*measureStep
		}
	}
	return next, worth
}

// measure takes one sample.
func measure(k kube.Cluster) error {
	raw, err := k.Run(nil, "get", "--raw", "/apis/metrics.k8s.io/v1beta1/pods") // no flags: with --request-timeout kubectl ignores the service account
	if err != nil {
		if strings.Contains(err.Error(), "could not find the requested resource") || strings.Contains(err.Error(), "NotFound") {
			return nil // this cluster has no metrics
		}
		return err
	}
	var m struct{ Items []podUse }
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return err
	}
	peaks := highest(m.Items)
	if len(peaks) == 0 {
		return nil
	}
	envs, err := k.Environments()
	if err != nil {
		return err
	}
	managed := map[string]bool{}
	for _, n := range envs {
		managed[n.Metadata.Name] = n.Metadata.DeletionTimestamp == nil
	}
	var l struct{ Items []kube.Workload }
	if err := k.Get(&l, "deployments,statefulsets", "-A"); err != nil {
		return err
	}
	var failures []error
	for _, w := range l.Items {
		memory, worth := raised(w, peaks[w.ID()])
		if !managed[w.Metadata.Namespace] || !worth {
			continue
		}
		record, err := json.Marshal(memory)
		if err == nil {
			err = k.Annotate(w, map[string]any{measuredKey: string(record)}, nil)
		}
		if err != nil && !errors.Is(err, kube.ErrChanged) { // the next sample is soon
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// DescribeMemory says for the UI what each container asks for and what it was seen to use.
func DescribeMemory(w kube.Workload) string {
	var parts []string
	for _, c := range w.Spec.Template.Spec.Containers {
		request := "no request"
		if r := quantity(c.Resources.Requests["memory"]) / (1 << 20); r > 0 {
			request = fmt.Sprintf("requests %.0f MiB", r)
			if !ownRequest(w, c) {
				request += " (set by Ploceus)"
			}
		}
		if m := measured(w)[c.Name]; m > 0 {
			request += fmt.Sprintf(", used up to %.0f MiB", m)
		}
		parts = append(parts, c.Name+" "+request)
	}
	return strings.Join(parts, "; ")
}

func keepMeasuring(k kube.Cluster) {
	for {
		if err := measure(k); err != nil {
			fmt.Fprintln(os.Stderr, "error: measuring memory:", err)
		}
		time.Sleep(measureTick)
	}
}
