// Package limits holds the environments of a team to its limit on memory: the server writes it into the quota of each.
package limits

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// The quota of an environment is in internal/lifetime/env.yaml.tmpl, which never names memory limits: an apply of it
// leaves what was written here.
const (
	quotaName = "ceiling"
	resource  = "limits.memory"
	// mark is the annotation on the quota with what was written here. A value without it is a cluster admin's, and stays
	// unless it lets the environment have more than its team allows.
	mark = "ploceus.dev/memory"
)

type quota struct {
	Metadata struct {
		Namespace, ResourceVersion string
		Annotations                map[string]string
	}
	Spec   struct{ Hard map[string]string }
	Status struct{ Used map[string]string }
}

// change is what a quota needs; an empty value takes the limit and its mark away.
type change struct {
	ns, version, value string
}

// decide says what the quota of an environment needs. In doubt, and where it isn't the server's, nothing.
func decide(n kube.Namespace, q quota, d people.Directory) (change, bool) {
	c := change{ns: n.Metadata.Name, version: q.Metadata.ResourceVersion}
	team, is := d.Teams[n.Metadata.Labels[kube.TeamLabel]]
	if !n.Managed() || n.Metadata.DeletionTimestamp != nil || !is || team.Limits.Unreadable {
		return c, false
	}
	has, marked := q.Spec.Hard[resource], q.Metadata.Annotations[mark]
	if gi := team.Limits.MemoryGi; gi != nil {
		c.value = strconv.Itoa(*gi) + "Gi"
		// As numbers: the same amount can be spelled otherwise, such as in bytes, and needs no write.
		if marked == "" && has != "" && kube.Quantity(has) < kube.Quantity(c.value) {
			return c, false
		}
		return c, marked != c.value || kube.Quantity(has) != kube.Quantity(c.value)
	}
	return c, marked != "" && kube.Quantity(marked) == kube.Quantity(has)
}

// write patches the quota as it was read; kube.ErrChanged when it changed meanwhile.
func write(k kube.Cluster, c change) error {
	var value any
	if c.value != "" {
		value = c.value
	}
	raw, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"resourceVersion": c.version, "annotations": map[string]any{mark: value}},
		"spec":     map[string]any{"hard": map[string]any{resource: value}},
	})
	if err != nil {
		return err
	}
	_, err = k.In(c.ns).Run(nil, "patch", "resourcequota", quotaName, "--type=merge", "-p", string(raw))
	if err != nil && strings.Contains(err.Error(), "(Conflict)") {
		return kube.ErrChanged
	}
	return err
}

// Set gives the quota of one environment what the limits of its team say, so that it need not wait for the loop.
func Set(k kube.Cluster, n kube.Namespace, d people.Directory) error {
	_, err := kube.UntilSettled(func() (int, error) {
		var q quota
		if err := k.In(n.Metadata.Name).Get(&q, "resourcequota", quotaName); err != nil {
			return 0, fmt.Errorf("resourcequota %s of %s: %w", quotaName, n.Metadata.Name, err)
		}
		c, needed := decide(n, q, d)
		if !needed {
			return 0, nil
		}
		return 0, write(k, c)
	})
	return err
}

// quotas lists those of all environments at once, by namespace: the server may list them by this name only.
func quotas(k kube.Cluster) (map[string]quota, error) {
	var list struct{ Items []quota }
	if err := k.Get(&list, "resourcequotas", "--all-namespaces", "--field-selector", "metadata.name="+quotaName); err != nil {
		return nil, err
	}
	by := map[string]quota{}
	for _, q := range list.Items {
		by[q.Metadata.Namespace] = q
	}
	return by, nil
}

// Used says of each environment how many bytes of memory limits its containers have together. One whose quota counts
// none is left out: that isn't known.
func Used(k kube.Cluster) (map[string]float64, error) {
	all, err := quotas(k)
	if err != nil {
		return nil, err
	}
	used := map[string]float64{}
	for ns, q := range all {
		if text := q.Status.Used[resource]; text != "" {
			used[ns] = kube.Quantity(text)
		}
	}
	return used, nil
}
