package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

const (
	defaultWarning    = 72 * time.Hour
	warningAnnotation = "ploceus.dev/delete-warning"
	deleteAtKey       = "delete-at"
)

type activityMap struct {
	Metadata struct{ Namespace, ResourceVersion string }
	Data     map[string]string
}

// lifetime is what decides about sleeping and deleting. A zero deleteAt means that deletion was not announced.
type lifetime struct {
	last, deleteAt                   time.Time
	sleepAfter, deleteAfter, warning time.Duration
	kept                             bool
}

func readLifetime(n namespace, data map[string]string) (lifetime, error) {
	l := lifetime{kept: n.Metadata.Labels[keepLabel] == "true", warning: defaultWarning}
	var errs [5]error
	l.last, errs[0] = time.Parse(time.RFC3339, data["last"])
	l.sleepAfter, errs[1] = time.ParseDuration(n.Metadata.Annotations[sleepAnnotation])
	l.deleteAfter, errs[2] = time.ParseDuration(n.Metadata.Annotations[delAnnotation])
	if text, ok := n.Metadata.Annotations[warningAnnotation]; ok {
		l.warning, errs[3] = time.ParseDuration(text)
	}
	if text, ok := data[deleteAtKey]; ok {
		l.deleteAt, errs[4] = time.Parse(time.RFC3339, text)
	}
	err := errors.Join(errs[:]...)
	if err == nil && (l.deleteAfter <= 0 || l.warning <= 0) {
		err = fmt.Errorf("%s and %s must be longer than zero", delAnnotation, warningAnnotation)
	}
	return l, err
}

// announced tells whether deleteAt belongs to the current idle time. An older one gave no warning about this one.
func (l lifetime) announced() bool {
	return !l.kept && !l.deleteAt.IsZero() && !l.deleteAt.Before(l.last.Add(l.deleteAfter+l.warning))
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
	case idle <= l.deleteAfter:
		s.withdraw = !l.deleteAt.IsZero()
	case !l.announced():
		s.announce = now.Add(l.warning)
	case now.After(l.deleteAt):
		return verdict{delete: true}
	}
	return s
}

func tend(out io.Writer, k kube, n namespace) error {
	var cm activityMap
	if err := k.get(&cm, "configmap", activity); err != nil {
		return err
	}
	l, err := readLifetime(n, cm.Data)
	if err != nil {
		return err
	}
	s, idle := l.next(time.Now()), time.Since(l.last).Round(time.Second)
	if s.delete {
		return k.expire(out, cm, idle)
	}
	var failures []error
	if s.withdraw {
		failures = append(failures, k.setDeleteAt(cm, nil))
	} else if !s.announce.IsZero() {
		at := s.announce.UTC().Format(time.RFC3339)
		fmt.Fprintf(out, "announce %s (idle %s): delete after %s\n", k.ns, idle, at)
		failures = append(failures, k.setDeleteAt(cm, at))
	}
	if len(failures) > 0 && errors.Is(failures[0], errChanged) { // somebody is active; the next round decides again
		fmt.Fprintf(out, "keep %s: changed in the meantime\n", k.ns)
		return nil
	}
	if s.sleep {
		count, err := k.sleep(func() bool { // somebody may have come back since the list was read
			var again activityMap
			return k.get(&again, "configmap", activity) == nil && again.Data["last"] == cm.Data["last"]
		})
		fmt.Fprintf(out, "sleep %s (idle %s): %d workloads\n", k.ns, idle, count)
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

// expire reads everything again right before deleting: somebody may have come back, or decided to keep the environment.
func (k kube) expire(out io.Writer, seen activityMap, idle time.Duration) error {
	var n namespace
	var cm activityMap
	if err := errors.Join(k.in("").get(&n, "namespace", k.ns), k.get(&cm, "configmap", activity)); err != nil {
		return err
	}
	l, err := readLifetime(n, cm.Data)
	if err != nil {
		return err
	}
	if cm.Metadata.ResourceVersion != seen.Metadata.ResourceVersion || !n.managed() || !l.next(time.Now()).delete {
		fmt.Fprintf(out, "keep %s: changed in the meantime\n", k.ns)
		return nil
	}
	fmt.Fprintf(out, "delete %s (idle %s)\n", k.ns, idle)
	_, err = k.in("").run(nil, "delete", "namespace", k.ns, "--wait=false")
	return err
}

// setDeleteAt changes nothing when there was activity since cm was read.
func (k kube) setDeleteAt(cm activityMap, at any) error {
	raw, err := json.Marshal(map[string]any{"metadata": map[string]any{"resourceVersion": cm.Metadata.ResourceVersion}, "data": map[string]any{deleteAtKey: at}})
	if err != nil {
		return err
	}
	_, err = k.run(nil, "patch", "configmap", activity, "--type=merge", "-p", string(raw))
	if err != nil && strings.Contains(err.Error(), "Conflict") {
		return errChanged
	}
	return err
}

// deletions returns when each announced environment will be deleted.
func deletions(k kube, envs []namespace) (map[string]time.Time, error) {
	var all struct{ Items []activityMap }
	if err := k.get(&all, "configmaps", "--all-namespaces", "--field-selector", "metadata.name="+activity); err != nil {
		return nil, err
	}
	data := map[string]map[string]string{}
	for _, cm := range all.Items {
		data[cm.Metadata.Namespace] = cm.Data
	}
	found := map[string]time.Time{}
	for _, n := range envs {
		if l, err := readLifetime(n, data[n.Metadata.Name]); err == nil && l.announced() {
			found[n.Metadata.Name] = l.deleteAt
		}
	}
	return found, nil
}

func envExtend(out io.Writer, ns string) error {
	k, err := developer(ns)
	if err != nil {
		return err
	}
	if err := k.touch(); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s extended: its idle time starts again now\n", ns)
	return nil
}
