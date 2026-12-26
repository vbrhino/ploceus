package lifetime

// The times that an environment can have of its own, and the most that a limit allows.

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// timeKeys are the annotations of a Namespace that hold times of its own, by the name of the setting.
var timeKeys = map[string]string{"sleep-after": kube.SleepAnnotation, "delete-after": kube.DeleteAnnotation}

// OwnTimes are the times that an environment was given for itself, as written; empty: it follows the policy.
func OwnTimes(n kube.Namespace) (sleepAfter, deleteAfter string) {
	return n.Metadata.Annotations[kube.SleepAnnotation], n.Metadata.Annotations[kube.DeleteAnnotation]
}

// Own are the settings for times that somebody gave; an empty one is left out.
func Own(sleepAfter, deleteAfter string) map[string]string {
	own := map[string]string{"sleep-after": sleepAfter, "delete-after": deleteAfter}
	maps.DeleteFunc(own, func(_, text string) bool { return text == "" })
	return own
}

// Given is p with these times in place of its own; an empty one keeps that of p.
func (p Policy) Given(sleepAfter, deleteAfter string) (Policy, error) {
	return p.with(Own(sleepAfter, deleteAfter))
}

// CheckMost says why these can't be the longest times that a limit allows; an empty one is no limit.
func CheckMost(sleepAfter, deleteAfter string) error {
	// Deletion counts from the sleep: with one that never comes nothing is ever deleted.
	if deleteAfter != "" && sleepAfter == "" {
		return errors.New("a limit on delete after needs one on sleep after, as deletion counts from the sleep")
	}
	p, err := DefaultPolicy.Given(sleepAfter, deleteAfter)
	if err == nil && (p.SleepAfter == never || p.DeleteAfter == never) {
		return errors.New("never is no limit: leave it out")
	}
	return err
}

// Capped are the times of its own that a new environment starts with: only where p is longer than the most; zero is no
// limit.
func (p Policy) Capped(sleep, asleep time.Duration) map[string]string {
	var own [2]string
	if sleep > 0 && p.SleepAfter > sleep {
		own[0] = Period(sleep)
	}
	if asleep > 0 && p.DeleteAfter > asleep {
		own[1] = Period(asleep)
	}
	return Own(own[0], own[1])
}

// SetTimes gives an environment these times of its own, and takes away those that aren't named. Its idle time starts
// first, so that shorter ones delete nothing at once.
func SetTimes(k kube.Cluster, n kube.Namespace, own map[string]string) error {
	notes := map[string]any{}
	for name, key := range timeKeys {
		notes[key] = nil // takes it away
		if text, ok := own[name]; ok {
			notes[key] = text
		}
	}
	if err := renew(k.In(n.Metadata.Name)); err != nil {
		return err
	}
	return writeRead(k, n, "annotations", notes)
}

// Keep keeps an environment for ever or lets it go, on the Namespace as it was read. Its idle time starts first.
func Keep(k kube.Cluster, n kube.Namespace, on bool) error {
	var value any
	if on {
		value = "true"
	}
	if err := renew(k.In(n.Metadata.Name)); err != nil {
		return err
	}
	return writeRead(k, n, "labels", map[string]any{kube.KeepLabel: value})
}

// writeRead patches the Namespace as it was read; kube.ErrChanged when somebody else wrote since.
func writeRead(k kube.Cluster, n kube.Namespace, field string, values map[string]any) error {
	raw, err := json.Marshal(map[string]any{"metadata": map[string]any{"resourceVersion": n.Metadata.ResourceVersion, field: values}})
	if err != nil {
		return err
	}
	_, err = k.Run(nil, "patch", "namespace", n.Metadata.Name, "--type=merge", "-p", string(raw))
	if err != nil && strings.Contains(err.Error(), "(Conflict)") {
		return kube.ErrChanged
	}
	return err
}
