package lifetime

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

type activityMap struct {
	Metadata struct{ Namespace, ResourceVersion string }
	Data     map[string]string
}

// lifetime is what decides about sleeping and deleting. A zero deleteAt means that deletion was not announced.
type lifetime struct {
	last, deleteAt                     time.Time
	sleepAfter, announceAfter, warning time.Duration
	kept                               bool
}

func readLifetime(p Policy, n kube.Namespace, data map[string]string) (lifetime, error) {
	l := lifetime{kept: n.Metadata.Labels[kube.KeepLabel] == "true"}
	var errs [3]error
	l.last, errs[0] = time.Parse(time.RFC3339, data["last"])
	p, errs[1] = p.Of(n)
	l.sleepAfter, l.warning = p.SleepAfter, min(p.warning, p.DeleteAfter)
	l.announceAfter = p.SleepAfter + p.DeleteAfter - l.warning
	if text, ok := data[kube.DeleteAtKey]; ok {
		l.deleteAt, errs[2] = time.Parse(time.RFC3339, text)
	}
	return l, errors.Join(errs[:]...)
}

// announced tells whether deleteAt belongs to the current idle time. An older one gave no warning about this one.
func (l lifetime) announced() bool {
	return !l.kept && !l.deleteAt.IsZero() && !l.deleteAt.Before(l.last.Add(l.announceAfter+l.warning))
}

type verdict struct {
	sleep, delete, withdraw bool
	announce                time.Time
}

func (l lifetime) next(now time.Time) verdict {
	if l.kept {
		return verdict{}
	}
	idle := now.Sub(l.last)
	s := verdict{sleep: idle > l.sleepAfter}
	switch {
	case idle <= l.announceAfter:
		s.withdraw = !l.deleteAt.IsZero()
	case !l.announced():
		s.announce = now.Add(l.warning)
	case now.After(l.deleteAt):
		return verdict{delete: true}
	}
	return s
}

func tend(out io.Writer, k kube.Cluster, p Policy, n kube.Namespace) error {
	var cm activityMap
	if err := k.Get(&cm, "configmap", kube.Activity); err != nil {
		return err
	}
	l, err := readLifetime(p, n, cm.Data)
	if err != nil {
		return err
	}
	s, idle := l.next(time.Now()), time.Since(l.last).Round(time.Second)
	if s.delete {
		return expire(k, out, cm, idle)
	}
	var failures []error
	if s.withdraw {
		failures = append(failures, setDeleteAt(k, cm, nil))
	} else if !s.announce.IsZero() {
		at := s.announce.UTC().Format(time.RFC3339)
		fmt.Fprintf(out, "announce %s (idle %s): delete after %s\n", k.NS, idle, at)
		failures = append(failures, setDeleteAt(k, cm, at))
	}
	if len(failures) > 0 && errors.Is(failures[0], kube.ErrChanged) { // somebody is active; the next round decides again
		fmt.Fprintf(out, "keep %s: changed in the meantime\n", k.NS)
		return nil
	}
	if s.sleep {
		count, err := Sleep(k, func() bool { // somebody may have come back since the list was read
			var again activityMap
			return k.Get(&again, "configmap", kube.Activity) == nil && again.Data["last"] == cm.Data["last"]
		})
		fmt.Fprintf(out, "sleep %s (idle %s): %d workloads\n", k.NS, idle, count)
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

// expire reads everything again right before deleting: somebody may have come back, or decided to keep the environment.
func expire(k kube.Cluster, out io.Writer, seen activityMap, idle time.Duration) error {
	var n kube.Namespace
	var cm activityMap
	p, err := ReadPolicy(k)
	if err := errors.Join(err, k.In("").Get(&n, "namespace", k.NS), k.Get(&cm, "configmap", kube.Activity)); err != nil {
		return err
	}
	l, err := readLifetime(p, n, cm.Data)
	if err != nil {
		return err
	}
	if cm.Metadata.ResourceVersion != seen.Metadata.ResourceVersion || !n.Managed() || !l.next(time.Now()).delete {
		fmt.Fprintf(out, "keep %s: changed in the meantime\n", k.NS)
		return nil
	}
	fmt.Fprintf(out, "delete %s (idle %s)\n", k.NS, idle)
	_, err = k.In("").Run(nil, "delete", "namespace", k.NS, "--wait=false")
	return err
}

// setDeleteAt changes nothing when there was activity since cm was read.
func setDeleteAt(k kube.Cluster, cm activityMap, at any) error {
	raw, err := json.Marshal(map[string]any{"metadata": map[string]any{"resourceVersion": cm.Metadata.ResourceVersion}, "data": map[string]any{kube.DeleteAtKey: at}})
	if err != nil {
		return err
	}
	_, err = k.Run(nil, "patch", "configmap", kube.Activity, "--type=merge", "-p", string(raw))
	if err != nil && strings.Contains(err.Error(), "Conflict") {
		return kube.ErrChanged
	}
	return err
}

// Deletions returns when each announced environment will be deleted.
func Deletions(k kube.Cluster, p Policy, envs []kube.Namespace) (map[string]time.Time, error) {
	var all struct{ Items []activityMap }
	if err := k.Get(&all, "configmaps", "--all-namespaces", "--field-selector", "metadata.name="+kube.Activity); err != nil {
		return nil, err
	}
	data := map[string]map[string]string{}
	for _, cm := range all.Items {
		data[cm.Metadata.Namespace] = cm.Data
	}
	found := map[string]time.Time{}
	for _, n := range envs {
		if l, err := readLifetime(p, n, data[n.Metadata.Name]); err == nil && l.announced() {
			found[n.Metadata.Name] = l.deleteAt
		}
	}
	return found, nil
}

func Extend(out io.Writer, ns string) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	return ExtendIn(out, k)
}

// ExtendIn extends with a cluster that the caller opened, and so with its time limit.
func ExtendIn(out io.Writer, k kube.Cluster) error {
	err := k.Touch()
	if kube.RefusedAsClosed(err) { // calling off a deletion goes on there, for who is a cluster admin
		admin, none := kube.Admin()
		if none != nil {
			return fmt.Errorf("environment %s is closed; ask a cluster admin to call off its deletion, or use Extend on the page of the server", k.NS)
		}
		k.Config = admin.Config
		err = k.Touch()
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s extended: its idle time starts again now\n", k.NS)
	return nil
}
