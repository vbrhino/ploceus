package lifetime

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/runs"
)

type activityMap struct {
	Metadata  struct{ Namespace, ResourceVersion string }
	Data      map[string]string
	Immutable bool
}

// A use stamped by a clock that is at most this far ahead still counts. Further ahead would keep an environment for ever
// without anybody having decided that.
const clockSlack = time.Hour

// claimed tells whether the record holds a claim, whether or not it still counts.
func (cm activityMap) claimed() bool {
	_, claimed := cm.Data[kube.DeletingKey]
	return claimed
}

// lifetime is what decides about sleeping and deleting. A zero deleteAt means that deletion was not announced.
type lifetime struct {
	last, deleteAt                     time.Time
	sleepAfter, announceAfter, warning time.Duration
	kept                               bool
	neverSleeps, neverDeleted          bool // decided by the times, before any sum
	fixed                              bool // the record can't be changed, so nothing is announced, claimed or deleted
}

// lastUse reads the time of the last use. One from before there was an environment says nothing about it.
func lastUse(n kube.Namespace, text string) (time.Time, error) {
	last, err := time.Parse(time.RFC3339, text)
	if err == nil && last.IsZero() {
		err = errors.New(lastWhy)
	}
	if made := n.Metadata.CreationTimestamp; err == nil && made != "" {
		var since time.Time
		if since, err = time.Parse(time.RFC3339, made); err == nil && last.Before(since.Add(-clockSlack)) {
			err = errors.New(lastWhy)
		}
	}
	if err != nil {
		return time.Time{}, err
	}
	return last, nil
}

// readRecord is readLifetime of a record of use as it is in the cluster.
func readRecord(p Policy, n kube.Namespace, cm activityMap) (lifetime, error) {
	data := cm.Data
	if cm.claimed() { // an announcement goes with the claim when the janitor gives the record back
		data = maps.Clone(data)
		delete(data, kube.DeleteAtKey)
	}
	l, err := readLifetime(p, n, data)
	l.fixed = cm.Immutable
	return l, err
}

func readLifetime(p Policy, n kube.Namespace, data map[string]string) (lifetime, error) {
	l := lifetime{kept: n.Metadata.Labels[kube.KeepLabel] == "true"}
	var errs [3]error
	l.last, errs[0] = lastUse(n, data["last"])
	p, errs[1] = p.Of(n)
	l.neverSleeps = errs[1] == nil && p.SleepAfter == never
	l.neverDeleted = l.neverSleeps || errs[1] == nil && p.DeleteAfter == never // deletion counts from the sleep
	l.sleepAfter, l.warning = p.SleepAfter, min(p.warning, p.DeleteAfter)
	l.announceAfter = p.SleepAfter + p.DeleteAfter - l.warning
	if text, ok := data[kube.DeleteAtKey]; ok {
		l.deleteAt, errs[2] = time.Parse(time.RFC3339, text)
	}
	return l, errors.Join(errs[:]...)
}

// announced tells whether deleteAt belongs to the current idle time. An older one gave no warning about this one.
func (l lifetime) announced() bool {
	return !l.kept && !l.neverDeleted && !l.fixed && !l.deleteAt.IsZero() && !l.deleteAt.Before(l.last.Add(l.announceAfter+l.warning))
}

// ahead tells whether the last use lies too far in the future to say how long ago it was.
func (l lifetime) ahead(now time.Time) bool { return l.last.After(now.Add(clockSlack)) }

type verdict struct {
	sleep, delete, withdraw bool
	announce                time.Time
}

func (l lifetime) next(now time.Time) verdict {
	if l.kept || l.ahead(now) {
		return verdict{}
	}
	idle := now.Sub(l.last)
	s := verdict{sleep: !l.neverSleeps && idle > l.sleepAfter}
	switch {
	case l.fixed:
	case l.neverDeleted || idle <= l.announceAfter:
		s.withdraw = !l.deleteAt.IsZero()
	case !l.announced():
		s.announce = now.Add(l.warning)
	case now.After(l.deleteAt):
		return verdict{delete: true}
	}
	return s
}

// reclaim reads the record of use. A claim that it finds was left by a janitor that stopped, or wasn't its own: the
// record is given back before anything is decided by it. One that another run can still be deleting on is left, as giving
// it back would let a use in; so is one on a record that can't be changed, which is never deleted.
func reclaim(out io.Writer, k kube.Cluster, n kube.Namespace) (activityMap, error) {
	var cm activityMap
	if err := k.Get(&cm, "configmap", kube.Activity); err != nil || !cm.claimed() || cm.Immutable {
		return cm, err
	}
	if kube.Running(cm.Data, time.Now()) {
		fmt.Fprintf(out, "keep %s: it was claimed for deletion a moment ago\n", k.NS)
		return cm, nil
	}
	fmt.Fprintf(out, "keep %s: it was claimed for deletion and is still there\n", k.NS)
	if err := giveBack(k, n); err != nil {
		return cm, err
	}
	var again activityMap
	err := k.Get(&again, "configmap", kube.Activity)
	return again, err
}

// giveBack takes the claim and the announcement off the record, and leaves the last use as it stands. Nothing is written
// for a namespace that is being deleted, or isn't the one that was read.
func giveBack(k kube.Cluster, n kube.Namespace) error {
	var there kube.Namespace
	switch err := k.In("").Get(&there, "namespace", k.NS); {
	case err != nil && strings.Contains(err.Error(), "NotFound"):
		return nil
	case err != nil:
		return err
	case there.Metadata.UID != n.Metadata.UID || there.Metadata.DeletionTimestamp != nil:
		return nil
	}
	for try := 0; ; try++ {
		var cm activityMap
		if err := k.Get(&cm, "configmap", kube.Activity); err != nil || !cm.claimed() || cm.Immutable {
			return err
		}
		err := patchRecord(k, cm, map[string]any{"data": map[string]any{kube.DeletingKey: nil, kube.DeleteAtKey: nil}})
		if try == 2 || !errors.Is(err, kube.ErrChanged) {
			return err
		}
	}
}

// A run counts as use only this long after its Job was made, or one that hangs would keep an environment for ever.
const runCounts = 24 * time.Hour

// running tells whether a run goes on in the environment, one that waits for room included.
func running(k kube.Cluster) (bool, error) {
	var jobs struct{ Items []runs.Job }
	if err := k.Get(&jobs, "jobs", "-l", kube.RunLabel); err != nil {
		return false, err
	}
	return slices.ContainsFunc(jobs.Items, func(j runs.Job) bool {
		made, err := time.Parse(time.RFC3339, j.Metadata.CreationTimestamp)
		return err == nil && time.Since(made) < runCounts && !j.Over()
	}), nil
}

func tend(out io.Writer, k kube.Cluster, p Policy, n kube.Namespace) error {
	cm, err := reclaim(out, k, n)
	if err == nil && cm.claimed() && !cm.Immutable { // nothing is decided over a claim
		return nil
	}
	if n.Metadata.Labels[kube.KeepLabel] == "true" {
		if err != nil && strings.Contains(err.Error(), "NotFound") {
			return nil
		}
		return err
	}
	if err != nil {
		return err
	}
	l, err := readRecord(p, n, cm)
	if err != nil {
		return err
	}
	if l.ahead(time.Now()) {
		fmt.Fprintf(out, "keep %s: %s\n", k.NS, aheadWhy)
		return nil
	}
	s, idle := l.next(time.Now()), time.Since(l.last).Round(time.Second)
	var unknown error // of the runs: without them nothing is stopped, announced or deleted
	if s.sleep || s.delete || !s.announce.IsZero() {
		on, err := running(k)
		switch {
		case err != nil:
			unknown, s = fmt.Errorf("nothing is slept, announced or deleted, as its runs can't be read: %w", err), verdict{withdraw: s.withdraw}
		case on:
			if err := k.Touch(); err != nil {
				return err
			}
			fmt.Fprintf(out, "keep %s: a run is going on\n", k.NS)
			return nil
		}
	}
	if s.delete {
		return expire(k, out, cm, idle)
	}
	var wrote error
	if s.withdraw {
		wrote = setDeleteAt(k, cm, nil)
	} else if !s.announce.IsZero() {
		at := s.announce.UTC().Format(time.RFC3339)
		fmt.Fprintf(out, "announce %s (idle %s): delete after %s\n", k.NS, idle, at)
		wrote = setDeleteAt(k, cm, at)
	}
	if errors.Is(wrote, kube.ErrChanged) { // somebody is active; the next round decides again
		fmt.Fprintf(out, "keep %s: changed in the meantime\n", k.NS)
		return unknown
	}
	failures := []error{unknown, wrote}
	if s.sleep {
		var unread error                     // of the last look at the record: nothing is stopped on it, and the run says it
		count, err := Sleep(k, func() bool { // somebody may have come back since the list was read
			var again activityMap
			unread = k.Get(&again, "configmap", kube.Activity)
			return unread == nil && again.Data["last"] == cm.Data["last"]
		})
		fmt.Fprintf(out, "sleep %s (idle %s): %d workloads\n", k.NS, idle, count)
		failures = append(failures, err, unread)
	}
	return errors.Join(failures...)
}

// expire reads everything again right before deleting: somebody may have come back, or decided to keep the environment.
// Then it claims the record, which tells every later use that it is too late, and deletes the namespace only as it was
// read before that.
func expire(k kube.Cluster, out io.Writer, seen activityMap, idle time.Duration) error {
	var n kube.Namespace
	var cm activityMap
	p, err := ReadPolicy(k)
	if err := errors.Join(err, k.In("").Get(&n, "namespace", k.NS), k.Get(&cm, "configmap", kube.Activity)); err != nil {
		return err
	}
	l, err := readRecord(p, n, cm)
	if err != nil {
		return err
	}
	changed := func() { fmt.Fprintf(out, "keep %s: changed in the meantime\n", k.NS) }
	if cm.Metadata.ResourceVersion != seen.Metadata.ResourceVersion || !n.Managed() || n.Metadata.DeletionTimestamp != nil || !l.next(time.Now()).delete {
		changed()
		return nil
	}
	// The runs need no second look: who starts one records the use first, which changes the record or meets the claim.
	err = patchRecord(k, cm, map[string]any{"data": map[string]any{kube.DeletingKey: kube.Now()}})
	if errors.Is(err, kube.ErrChanged) {
		changed()
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "delete %s (idle %s)\n", k.NS, idle)
	err = deleteRead(k, n)
	if err == nil {
		return nil
	}
	// No answer doesn't say that nothing happened.
	// A timeout that the API server tells of doesn't either: the request can still be under way there.
	said := err.Error()
	answered := strings.Contains(said, "Error from server") && !strings.Contains(said, "Timeout") && !strings.Contains(said, "timed out")
	var there kube.Namespace
	switch unread := k.In("").Get(&there, "namespace", k.NS); {
	case unread != nil && strings.Contains(unread.Error(), "NotFound"):
		return nil
	case unread != nil: // the claim stays for the next round
		return errors.Join(err, unread)
	case there.Metadata.UID != n.Metadata.UID || there.Metadata.DeletionTimestamp != nil:
		return nil
	case !answered: // the call can still arrive, so nobody is let in before the next round
		return err
	}
	if strings.Contains(err.Error(), "(Conflict)") {
		changed()
		err = nil
	}
	return errors.Join(err, giveBack(k, n))
}

// deleteRead deletes the namespace only while it is as it was read.
func deleteRead(k kube.Cluster, n kube.Namespace) error {
	options, err := kube.DeleteOptions(map[string]string{"uid": n.Metadata.UID, "resourceVersion": n.Metadata.ResourceVersion})
	if err != nil {
		return err
	}
	_, err = k.In("").Run(options, "delete", "--raw", "/api/v1/namespaces/"+k.NS, "-f", "-")
	return err
}

// setDeleteAt changes nothing when there was activity since cm was read.
func setDeleteAt(k kube.Cluster, cm activityMap, at any) error {
	return patchRecord(k, cm, map[string]any{"data": map[string]any{kube.DeleteAtKey: at}})
}

// patchRecord writes on the record as it was read; kube.ErrChanged when somebody else wrote since.
func patchRecord(k kube.Cluster, cm activityMap, patch map[string]any) error {
	patch["metadata"] = map[string]any{"resourceVersion": cm.Metadata.ResourceVersion}
	raw, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	_, err = k.Run(nil, "patch", "configmap", kube.Activity, "--type=merge", "-p", string(raw))
	if err != nil && strings.Contains(err.Error(), "Conflict") {
		return kube.ErrChanged
	}
	return err
}

// The reasons are our own words: what a record says can be written by people in the environment.
const (
	aheadWhy     = "its last use is more than an hour ahead of the clock"
	missingWhy   = "it has no record of its last use"
	lastWhy      = "the time of its last use can't be read"
	announcedWhy = "the time of its announced deletion can't be read"
	fixedWhy     = "its record of use can't be changed"
	timesWhy     = "its own times can't be read"
)

// The way out of unreadable times, which is the one of the place that shows it: on the page an admin of the team or a
// global admin sets them again, which writes those annotations anew; from a laptop only a cluster admin reaches them.
const (
	timesOnServer = "an admin of the team or a global admin sets them again under Sleep settings"
	timesOnLaptop = "a cluster admin corrects or removes the annotations " + kube.SleepAnnotation + " and " + kube.DeleteAnnotation
)

// Outlook is what the janitor will do about deleting one environment.
type Outlook struct {
	At       time.Time // of the announced deletion; zero when none is
	Later    bool      // At is later than the policy gives
	Stays    string    // why it can't expire; empty when it can, or when somebody decided that it stays
	NoExtend bool      // extending doesn't end that
	Deleting bool      // the janitor claimed it

	LastUse time.Time // zero when it can't be read
	// Goes is when the janitor deletes it if nobody uses it from now on, announced or not; zero when it can't be told or
	// never happens.
	Goes time.Time
}

// WayOut says who ends what Stays tells, where that is shown. Only the times depend on the place: the rest ends with use,
// which every surface has its own word for.
func (o Outlook) WayOut(onServer bool) string {
	if o.Stays != timesWhy {
		return ""
	}
	if onServer {
		return timesOnServer
	}
	return timesOnLaptop
}

// outlook judges one environment by the same reading as next. A nil record is one that isn't there.
func outlook(p Policy, n kube.Namespace, record *activityMap, now time.Time) Outlook {
	var cm activityMap
	if record != nil {
		cm = *record
	}
	l, err := readRecord(p, n, cm)
	var o Outlook
	claimed := kube.Claim(cm.Data, now)
	if err == nil && l.announced() {
		o.At, o.Later = l.deleteAt, l.deleteAt.After(now.Add(l.warning+clockSlack))
	}
	_, wrong := p.Of(n)
	_, lastErr := lastUse(n, cm.Data["last"])
	switch {
	case l.kept:
	case wrong != nil:
		o.Stays, o.NoExtend = timesWhy, true
	case l.neverDeleted:
	case record == nil:
		if n.Metadata.Labels[kube.ClosedLabel] != kube.Cleaning { // a clean-up is replacing it
			o.Stays = missingWhy
		}
	case lastErr != nil:
		o.Stays = lastWhy
	case err != nil:
		o.Stays = announcedWhy
	case l.ahead(now):
		o.Stays = aheadWhy
	case l.fixed:
		o.Stays = fixedWhy
	case claimed: // last: the janitor claims none of the above
		o.Deleting = true
	}
	return o
}

// whenDeleted tells when the janitor deletes an environment if p is the policy from now on, nobody uses it and nothing
// else changes. Zero: it doesn't. An error: that can't be told. It follows next, step by step.
func whenDeleted(p Policy, n kube.Namespace, record *activityMap, now time.Time) (time.Time, error) {
	if n.Metadata.DeletionTimestamp != nil || n.Metadata.Labels[kube.KeepLabel] == "true" {
		return time.Time{}, nil
	}
	var cm activityMap
	if record != nil {
		cm = *record
	}
	l, err := readRecord(p, n, cm)
	switch {
	case l.neverDeleted:
		return time.Time{}, nil
	case record == nil:
		return time.Time{}, errors.New(missingWhy)
	case err != nil:
		return time.Time{}, err
	case l.ahead(now):
		return time.Time{}, errors.New(aheadWhy)
	case l.fixed, kube.Claim(cm.Data, now): // claimed: it goes now, or the janitor gives the record back and announces anew
		return time.Time{}, nil
	}
	due := now.Sub(l.last) > l.announceAfter
	switch {
	// An announcement of an environment that isn't due is withdrawn.
	case l.announced() && due:
		if l.deleteAt.Before(now) {
			return now, nil
		}
		return l.deleteAt, nil
	case due:
		return now.Add(l.warning), nil
	}
	return l.last.Add(l.announceAfter + l.warning), nil
}

// Soon is how far ahead WouldDelete looks.
const Soon = 72 * time.Hour

// Going is an environment that the janitor would delete soon.
type Going struct {
	Name   string
	At     time.Time
	Anyway bool // by then the present policy deletes it too
}

// wouldDelete gives what the janitor would delete within Soon if proposed were the policy from now on, soonest first, and
// of how many that can't be told. A present policy that is nil can't be read: by that one nothing is deleted.
func wouldDelete(present *Policy, proposed Policy, envs []kube.Namespace, records map[string]*activityMap, now time.Time) (going []Going, unknown int) {
	for _, n := range envs {
		name := n.Metadata.Name
		at, err := whenDeleted(proposed, n, records[name], now)
		switch {
		case err != nil:
			unknown++
		case !at.IsZero() && !at.After(now.Add(Soon)):
			g := Going{Name: name, At: at}
			if present != nil {
				before, err := whenDeleted(*present, n, records[name], now)
				g.Anyway = err == nil && !before.IsZero() && !before.After(at)
			}
			going = append(going, g)
		}
	}
	slices.SortFunc(going, func(a, b Going) int { return cmp.Or(a.At.Compare(b.At), strings.Compare(a.Name, b.Name)) })
	return going, unknown
}

// WouldDelete is wouldDelete on the environments as their records say now.
func WouldDelete(k kube.Cluster, present *Policy, proposed Policy, envs []kube.Namespace) ([]Going, int, error) {
	records, err := activities(k)
	if err != nil {
		return nil, 0, err
	}
	now, err := k.Time()
	if err != nil {
		return nil, 0, err
	}
	going, unknown := wouldDelete(present, proposed, envs, records, now)
	return going, unknown, nil
}

// activities are the records of use of all environments, by namespace.
func activities(k kube.Cluster) (map[string]*activityMap, error) {
	var all struct{ Items []activityMap }
	if err := k.Get(&all, "configmaps", "--all-namespaces", "--field-selector", "metadata.name="+kube.Activity); err != nil {
		return nil, err
	}
	records := map[string]*activityMap{}
	for _, cm := range all.Items {
		records[cm.Metadata.Namespace] = &cm
	}
	return records, nil
}

// Deletions returns the outlook of each environment that isn't being deleted. With an error about the clock it holds
// what could be told without it.
func Deletions(k kube.Cluster, p Policy, envs []kube.Namespace) (map[string]Outlook, error) {
	records, err := activities(k)
	if err != nil {
		return nil, err
	}
	now, asked := time.Now(), false
	var clock error
	found := map[string]Outlook{}
	for _, n := range envs {
		if n.Metadata.DeletionTimestamp != nil {
			continue
		}
		name := n.Metadata.Name
		o := outlook(p, n, records[name], now)
		// The clock of a laptop can be far behind: what looks ahead by it is judged again by that of the cluster.
		claim := records[name] != nil && records[name].claimed()
		if (o.Later || o.Stays == aheadWhy || claim) && !asked {
			asked = true
			var theirs time.Time
			if theirs, clock = k.Time(); clock == nil {
				now = theirs
			}
			o = outlook(p, n, records[name], now)
		}
		if clock != nil {
			o.Later = false
			if o.Stays == aheadWhy {
				o.Stays = ""
			}
		}
		if record := records[name]; record != nil {
			// What can't be read is zero, and left out.
			o.LastUse, _ = lastUse(n, record.Data["last"])
		}
		o.Goes, _ = whenDeleted(p, n, records[name], now)
		found[name] = o
	}
	return found, clock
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
	err := renew(k)
	if kube.RefusedAsClosed(err) { // calling off a deletion goes on there, for who is a cluster admin
		admin, none := kube.Admin()
		if none != nil {
			return fmt.Errorf("environment %s is closed; ask a cluster admin to call off its deletion, or use Extend on the page of the server", k.NS)
		}
		k.Config = admin.Config
		err = renew(k)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s extended: its idle time starts again now\n", k.NS)
	return nil
}

// renew records activity, and makes the record anew when there is none or it can't be changed. Stopped halfway there is
// none, which deletes nothing, and the next time makes it.
func renew(k kube.Cluster) error {
	err := k.Touch()
	var gone kube.Deleting
	late := errors.As(err, &gone)
	if kube.RefusedAsClosed(err) {
		return err
	}
	// Read also after a write that passed: one that changes nothing, as of a second use within the same second, passes on
	// a record that can't be changed.
	var cm activityMap
	switch wrong := k.Get(&cm, "configmap", kube.Activity); {
	case late: // only a record that can't be changed, on which no run can be deleting any more, is made anew all the same
		if wrong != nil || !cm.Immutable {
			return err
		}
		if now, unknown := k.Time(); unknown != nil || kube.Running(cm.Data, now) {
			return err
		}
		if err := k.Drop(kube.Activity); err != nil {
			return notEnough(k.NS, err)
		}
	case wrong != nil && strings.Contains(wrong.Error(), "NotFound"):
	case wrong != nil:
		return cmp.Or(err, wrong)
	case !cm.Immutable:
		return err
	default:
		if err := k.Drop(kube.Activity); err != nil {
			return notEnough(k.NS, err)
		}
	}
	_, err = k.Run(nil, "create", "configmap", kube.Activity, "--from-literal=last="+kube.Now())
	switch {
	case err != nil && strings.Contains(err.Error(), "already exists"): // made meanwhile
		return k.Touch()
	case err != nil && strings.Contains(err.Error(), "because it is being terminated"): // deleted meanwhile
		return kube.Deleting{NS: k.NS}
	}
	return notEnough(k.NS, err)
}

// notEnough says what to do when the key that the caller has doesn't allow to make the record anew.
func notEnough(ns string, err error) error {
	// A create says that it is forbidden without the reason in brackets.
	if err == nil || kube.RefusedAsClosed(err) || !kube.Forbidden(err) && !strings.Contains(err.Error(), "cannot create resource") {
		return err
	}
	return fmt.Errorf("you may not make the record of use of %s anew; ask a cluster admin, or use Extend on the page of the server: %w", ns, err)
}
