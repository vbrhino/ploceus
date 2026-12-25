package clean

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/jobs"
	"github.com/vbrhino/ploceus/internal/kube"
	"golang.org/x/mod/semver"
)

const tendEvery = 5 * time.Second

const (
	mostRepos = 50 // noted: the record they come from can be forged
	longRepo  = 40
)

// Tend closes what closer names and goes on with every clean-up until ctx ends. What goes wrong is said once, and tried
// again the next round.
func Tend(ctx context.Context, log io.Writer, closer *Closer) {
	said := ""
	for {
		k, err := kube.Admin()
		if err == nil {
			k.Steady, k.OwnClock = true, true
			err = round(k, closer)
		}
		now := ""
		if err != nil {
			now = err.Error()
		}
		if now != said && now != "" {
			fmt.Fprintln(log, "clean-up:", now)
		}
		said = now
		select {
		case <-ctx.Done():
			return
		case <-time.After(tendEvery):
		}
	}
}

// round closes the environments whose owner left and takes every one that is being cleaned a step further. One that
// fails doesn't stop the others.
func round(k kube.Cluster, closer *Closer) error {
	envs, err := k.Environments()
	if err != nil {
		return err
	}
	var failed []error
	if closer != nil {
		failed = append(failed, closer.sweep(k, envs))
	}
	for _, n := range envs {
		value := n.Metadata.Labels[kube.ClosedLabel]
		if n.Metadata.DeletionTimestamp != nil || value != kube.Cleaning && value != kube.Settling {
			continue
		}
		if err := pass(k, n, time.Now().UTC()); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", n.Metadata.Name, err))
		}
	}
	return errors.Join(failed...)
}

func pass(k kube.Cluster, n kube.Namespace, now time.Time) error {
	in := k.In(n.Metadata.Name)
	if n.Metadata.Labels[kube.ClosedLabel] == kube.Cleaning {
		if err := fenced(in); err != nil {
			return blind(k, n, err)
		}
		if n.Metadata.Annotations[kube.DefaultNote] == "" {
			return note(k, n, now)
		}
		if jobs.Configured() {
			if err := jobs.Remove(k, n.Metadata.Name); err != nil {
				return err
			}
		}
	}
	all, err := look(in, config.Current.SecretStore != "")
	if err != nil {
		return err
	}
	return act(k, n, plan(n, all, now))
}

// blind writes down, when the server has no binding there, what to do: nothing goes on without it, and the page has to
// say why. A create says that it is forbidden without the reason in brackets.
func blind(k kube.Cluster, n kube.Namespace, err error) error {
	if !kube.Forbidden(err) && !strings.Contains(err.Error(), "cannot create resource") {
		return err
	}
	said := "the server may not look into this environment; " + kube.Rebind(n.Metadata.Name)
	return errors.Join(err, patch(k, n, nil, map[string]any{kube.LeftNote: said}))
}

// fenced says whether the API server refuses by now what is made there by who is inside: the server asks for itself.
func fenced(k kube.Cluster) error {
	_, err := k.Run(nil, "create", "configmap", "ploceus-fence", "--dry-run=server")
	switch {
	case kube.RefusedAsClosed(err):
		return nil
	case err != nil:
		return err
	}
	return errors.New("the API server doesn't refuse anything there yet")
}

// note writes down, once, what the clean-up needs to know of before it takes it away. The activity record is new from
// here, so that it expires as every other when nobody decides, and an announced deletion is off. A record that is held
// doesn't keep what runs from being taken away: it is replaced when that is done.
func note(k kube.Cluster, n kube.Namespace, now time.Time) error {
	in := k.In(n.Metadata.Name)
	var account Object
	if err := optional(in, &account, "serviceaccount", "default"); err != nil {
		return err
	}
	var repos, infra struct{ Data map[string]string }
	if err := errors.Join(optional(in, &repos, "configmap", kube.ReposState), optional(in, &infra, "configmap", kube.InfraState)); err != nil {
		return err
	}
	stamp := now.Format(time.RFC3339)
	notes := map[string]any{
		kube.DefaultNote: cmp.Or(account.Metadata.UID, "-"),
		kube.ReposNote:   names(slices.Sorted(maps.Keys(repos.Data))),
		kube.InfraNote:   chartOf(infra.Data[kube.InfraKey]),
	}
	if n.Metadata.Annotations[kube.CleanSinceNote] == "" {
		notes[kube.CleanSinceNote] = stamp
	}
	held := renewActivity(in, stamp)
	if held == nil {
		notes[kube.LastNote] = stamp
	}
	return errors.Join(held, patch(k, n, nil, notes))
}

func renewActivity(k kube.Cluster, stamp string) error {
	if err := drop(k, kube.Activity); err != nil {
		return err
	}
	_, err := k.Run(nil, "create", "configmap", kube.Activity, "--from-literal=last="+stamp)
	return err
}

// held is a record that stays although it was deleted.
type held struct{ name, finalizer string }

func (h held) Error() string { return "configmap " + h.name + " " + kube.Held(h.finalizer) }

// drop deletes a record and doesn't wait for it: whoever was admin there can have held it, and the server may not read
// all of them. The answer to the deletion is the object while something holds it.
func drop(k kube.Cluster, name string) error {
	out, err := k.Run(nil, "delete", "--raw", "/api/v1/namespaces/"+k.NS+"/configmaps/"+name)
	if err != nil {
		if strings.Contains(err.Error(), "(NotFound)") {
			return nil
		}
		return err
	}
	var o Object
	if json.Unmarshal([]byte(out), &o) == nil && o.Kind == "ConfigMap" && len(o.Metadata.Finalizers) > 0 {
		return held{name, o.Metadata.Finalizers[0]}
	}
	return nil
}

// names keeps of the record of a person, who may have forged it, only what can be the name of a repository.
func names(all []string) string {
	all = slices.DeleteFunc(all, func(name string) bool { return len(name) > longRepo || !kube.NamePattern.MatchString(name) })
	return strings.Join(all[:min(len(all), mostRepos)], ",")
}

// chartOf is the chart and version of a record of infra; nothing when it holds none that can be.
func chartOf(record string) string {
	var applied kube.Applied
	if json.Unmarshal([]byte(record), &applied) != nil || len(applied.Chart) > 200 || !semver.IsValid("v"+applied.Version) {
		return ""
	}
	raw, _ := json.Marshal(kube.Applied{Chart: applied.Chart, Version: applied.Version})
	return string(raw)
}

// optional reads an object that need not be there.
func optional(k kube.Cluster, into any, kind, name string) error {
	err := k.Get(into, kind, name)
	if err != nil && strings.Contains(err.Error(), "NotFound") {
		return nil
	}
	return err
}

// records makes the records of an environment anew, none of which may be of before: one can be forged, or be one that
// can't be changed. Of the infra the chart and version stay, so that it isn't taken back to an older one, and the mark for
// the next deploy to drop the history of the release, which it may not read.
func records(k kube.Cluster, n kube.Namespace) error {
	infra := kube.Applied{}
	_ = json.Unmarshal([]byte(n.Metadata.Annotations[kube.InfraNote]), &infra)
	infra = kube.Applied{Chart: infra.Chart, Version: infra.Version, Components: []string{}, Cleaned: true}
	raw, err := json.Marshal(infra)
	if err != nil {
		return err
	}
	for _, name := range []string{kube.ReposState, kube.DeploysState, kube.InfraState, kube.LeftoversState, kube.TimesState, kube.InfraLock} {
		if err := drop(k, name); err != nil {
			return err
		}
	}
	// "already exists" is a failure here: then it is still the one of before.
	if _, err := k.Run(nil, "create", "configmap", kube.ReposState); err != nil {
		return err
	}
	_, err = k.Run(nil, "create", "configmap", kube.InfraState, "--from-literal="+kube.InfraKey+"="+string(raw))
	return err
}

// act does what was decided. What is left is written also when something fails, or nobody would learn what.
func act(k kube.Cluster, n kube.Namespace, t todo) error {
	in := k.In(n.Metadata.Name)
	var failed []error
	for _, o := range t.delete {
		failed = append(failed, remove(in, o))
	}
	notes, labels := map[string]any{}, map[string]any{}
	if t.records {
		err := finish(in, n, notes)
		if h := (held{}); errors.As(err, &h) {
			t.left = h.Error()
		}
		failed = append(failed, err)
	}
	if said := n.Metadata.Annotations[kube.LeftNote]; t.left != said {
		notes[kube.LeftNote] = nil // what was said before doesn't hold any more
		if t.left != "" {
			notes[kube.LeftNote] = t.left
		}
	}
	if t.next != "" && errors.Join(failed...) == nil {
		moveOn(t.next, labels, notes)
	}
	if len(notes) > 0 || len(labels) > 0 {
		failed = append(failed, patch(k, n, labels, notes))
	}
	return errors.Join(failed...)
}

// finish replaces the records, once nothing is left: the activity record too, when that wasn't done at the start. It is
// noted, as its time counts towards the expiry and mustn't start again with every pass.
func finish(k kube.Cluster, n kube.Namespace, notes map[string]any) error {
	if n.Metadata.Annotations[kube.LastNote] == "" {
		stamp := time.Now().UTC().Format(time.RFC3339)
		if err := renewActivity(k, stamp); err != nil {
			return err
		}
		notes[kube.LastNote] = stamp
	}
	return records(k, n)
}

// moveOn writes the next value of the label. The time of settling is taken now, when nothing was found: the tokens of
// before are good for a moment from here.
func moveOn(next string, labels, notes map[string]any) {
	labels[kube.ClosedLabel] = next
	notes[kube.SettlingNote] = nil
	if next == kube.Settling {
		notes[kube.SettlingNote] = time.Now().UTC().Format(time.RFC3339)
	}
	if next != kube.Cleaning {
		notes[kube.LeftNote] = nil
	}
}

// patch writes on the Namespace as it was read. When somebody else wrote since, the next pass reads and decides again.
func patch(k kube.Cluster, n kube.Namespace, labels, notes map[string]any) error {
	err := write(k, n, labels, notes)
	if errors.Is(err, kube.ErrChanged) {
		return nil
	}
	return err
}

// write patches the Namespace as it was read; kube.ErrChanged when it changed meanwhile. A nil value takes one away.
func write(k kube.Cluster, n kube.Namespace, labels, notes map[string]any) error {
	change := map[string]any{"resourceVersion": n.Metadata.ResourceVersion}
	// Left out when there is nothing: null would take all of them away.
	for field, values := range map[string]map[string]any{"labels": labels, "annotations": notes} {
		if len(values) > 0 {
			change[field] = values
		}
	}
	raw, err := json.Marshal(map[string]any{"metadata": change})
	if err != nil {
		return err
	}
	_, err = k.Run(nil, "patch", "namespace", n.Metadata.Name, "--type=merge", "-p", string(raw))
	if err != nil && strings.Contains(err.Error(), "(Conflict)") {
		return kube.ErrChanged
	}
	return err
}
