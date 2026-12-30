// Package audit is the log of who asked for which change: a ring of ConfigMaps beside the server, which outlives the
// environments and can't grow without end.
package audit

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

const (
	// Ring is the number of ConfigMaps, each of which holds up to size entries, and fewer when they are long.
	Ring = 16
	size = 500
	// roomy is how many bytes of keys and entries one of them takes: the API server refuses more than 1 MiB.
	roomy = 768 << 10
	// choiceSize holds the longest choice of repositories that a team can make, as a whole: nothing else says who was
	// let in.
	choiceSize = 32 << 10
	namespace  = "ploceus-system"
	maxAge     = 90 * 24 * time.Hour
	// manyRefusals within an hour are written down one by one; what follows is only counted.
	manyRefusals = 100
	stamp        = "20060102T150405.000Z"
	// nameSize is that of a name, a key, an environment and a team in an entry.
	nameSize = 40
)

// Name is that of one ConfigMap of the ring. platform/chart/templates/server.yaml makes them.
func Name(i int) string { return "ploceus-audit-" + strconv.Itoa(i) }

// Entry is one change that somebody asked for. Every field is chosen on its own: no body, output or error text.
type Entry struct {
	At      string `json:"at"`
	Who     string `json:"who"`
	ID      string `json:"id,omitempty"` // the key of the person in internal/people
	Checked bool   `json:"checked"`      // false in every entry of a name that nobody checked
	Action  string `json:"action"`
	Env     string `json:"env,omitempty"`
	Team    string `json:"team,omitempty"`
	What    string `json:"what,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Outcome string `json:"outcome"` // asked, done, refused or failed
}

// Shown is the entry as it is shown: one can have been written by hand, so one line each, and cut.
func (e Entry) Shown() Entry {
	for _, field := range []*string{&e.At, &e.Who, &e.Action, &e.Env, &e.Team, &e.What, &e.Detail, &e.Outcome} {
		room := 100
		if field == &e.What {
			room = e.room(room)
		}
		*field = kube.OneLine(*field, room)
	}
	return e
}

// room is how much of What is kept. A choice of repositories stays whole, and so do those that a clean-up deploys
// again, but not of one that was refused: whoever is signed in can ask for that, and would push the ring on.
func (e Entry) room(otherwise int) int {
	if (e.Action == "catalog" || e.Action == "clean") && e.Outcome != "refused" {
		return choiceSize
	}
	return otherwise
}

// Filter narrows what is read; what is left empty lets everything through.
type Filter struct {
	Env, Person string
	From        time.Time
}

// Keeps says whether an entry passes. One whose time can't be read is never too old.
func (f Filter) Keeps(e Entry) bool {
	at, err := time.Parse(time.RFC3339, e.At)
	// The log holds a long name cut.
	person := f.Person == "" || strings.EqualFold(e.Who, f.Person) || strings.EqualFold(e.Who, kube.OneLine(f.Person, nameSize))
	return person && (f.Env == "" || e.Env == f.Env) && (err != nil || !at.Before(f.From))
}

// Log writes the ring. Only one process does: the server, of which there is one.
type Log struct {
	// Limit is that of each call, whoever asked for the entry: one that hangs keeps every other entry waiting for mu, and
	// the clean-up writes its own with the people locked.
	Limit time.Duration
	out   io.Writer

	mu      sync.Mutex
	loaded  bool
	current int // the ConfigMap that gets the next entry
	filled  int // entries in it
	held    int // and their bytes

	refusals sync.Mutex
	since    time.Time // of the hour that refused counts
	refused  int
	rest     string // key of the entry that counts what is too much
	restAt   int    // and the ConfigMap that holds it

	noted Repeats
}

// So many lines of a kind that strangers cause are printed in a minute.
const printed = 10

// Repeats keeps what strangers can cause over and over from filling the output. The zero value is ready.
type Repeats struct {
	mu   sync.Mutex
	seen map[string]int // by kind, since the first of a minute
}

// Do calls line for the first ten of a kind in a minute. The others are counted, and when the minute ends rest is called
// with their number.
func (r *Repeats) Do(kind string, line func(), rest func(more int)) {
	r.mu.Lock()
	if r.seen == nil {
		r.seen = map[string]int{}
	}
	r.seen[kind]++
	n := r.seen[kind]
	if n == 1 {
		// Not by the next one of the kind: after the last one none comes.
		time.AfterFunc(time.Minute, func() {
			r.mu.Lock()
			more := r.seen[kind] - printed
			delete(r.seen, kind)
			r.mu.Unlock()
			if more > 0 {
				rest(more)
			}
		})
	}
	r.mu.Unlock()
	if n <= printed {
		line()
	}
}

// New writes each entry to out too: a cluster that collects output keeps it where a taken-over server can't change it.
func New(out io.Writer) *Log { return &Log{Limit: kube.RunLimit, out: out} }

// cluster opens the ring for the server. It has no right to the trial create by which the cluster tells its time, and
// an entry is written also when whoever asked is gone.
func cluster() (kube.Cluster, error) {
	k, err := kube.Admin()
	k.Steady, k.OwnClock = true, true
	return k.In(namespace), err
}

// Begin writes down that a change was asked for, and gives what End needs.
func (l *Log) Begin(e Entry) (string, error) {
	e.Outcome = "asked"
	k, now, err := l.open()
	if err != nil {
		return "", err
	}
	e = clean(e, now)
	key := newKey(now)
	at, err := l.add(k, now, key, e)
	if err != nil {
		return "", err
	}
	l.print(e)
	return strconv.Itoa(at) + "/" + key, nil
}

// End writes the same entry again, with its outcome. When that fails it stays on "asked".
func (l *Log) End(begun string, e Entry) {
	at, key := spot(begun)
	k, now, err := l.open()
	if err == nil {
		e = clean(e, moment(key, now))
		err = write(k, at, key, e)
	}
	l.print(e)
	if err != nil {
		fmt.Fprintf(l.out, "the audit log keeps %q for %s: %v\n", "asked", key, err)
	}
}

// Drop takes an entry out of the ring again; the output gets it all the same. When that fails the entry is as it was.
func (l *Log) Drop(begun string, e Entry) error {
	at, key := spot(begun)
	k, now, err := l.open()
	if err != nil {
		return err
	}
	// In a merge patch null takes the key away, so this needs no other right than writing it did.
	body, err := json.Marshal(map[string]any{"data": map[string]any{key: nil}})
	if err != nil {
		return err
	}
	if err := patch(k, at, string(body)); err != nil {
		return err
	}
	l.mu.Lock()
	if l.current == at {
		l.filled--
		l.held -= length(key, clean(e, moment(key, now)))
	}
	l.mu.Unlock()
	l.print(clean(e, moment(key, now)))
	return nil
}

// spot is what Begin gave: the ConfigMap and the key of an entry.
func spot(begun string) (at int, key string) {
	number, key, _ := strings.Cut(begun, "/")
	at, _ = strconv.Atoi(number)
	return at, key
}

// moment is that of Begin, which the key holds.
func moment(key string, otherwise time.Time) time.Time {
	at, err := time.Parse(stamp, key[:min(len(key), len(stamp))])
	if err != nil {
		return otherwise
	}
	return at
}

// Note tells the output only of what changes no environment, such as a sign-in: it takes no place in the ring, so that
// strangers can't push anything out of it. What can be caused over and over, such as without a session, is counted when
// there is much of it.
func (l *Log) Note(e Entry) {
	e = clean(e, time.Now())
	switch kind := e.Action + " " + e.Outcome; kind {
	case "login asked", "session failed", "session refused", "change refused":
		l.noted.Do(kind, func() { l.print(e) }, func(more int) {
			l.print(clean(Entry{Action: e.Action, Outcome: e.Outcome, Detail: fmt.Sprintf("%d more within the minute", more)}, time.Now()))
		})
	default:
		l.print(e)
	}
}

// Refused writes down a change that was not allowed. Who may do nothing can't push the rest out of the ring: after many
// within an hour, one entry counts the others.
func (l *Log) Refused(e Entry) {
	e.Outcome = "refused"
	l.refusals.Lock()
	defer l.refusals.Unlock()
	k, now, err := l.open()
	if err != nil {
		l.print(e)
		fmt.Fprintln(l.out, "the audit log can't be written:", err)
		return
	}
	e = clean(e, now)
	l.print(e)
	if now.Sub(l.since) >= time.Hour {
		l.since, l.refused, l.rest = now, 0, ""
	}
	l.refused++
	if l.refused <= manyRefusals {
		_, err = l.add(k, now, newKey(now), e)
	} else {
		err = l.count(k, now)
	}
	if err != nil {
		fmt.Fprintln(l.out, "the audit log can't be written:", err)
	}
}

// count writes the entry for the refusals that are too many. It takes one place in the ring, however often it is written.
func (l *Log) count(k kube.Cluster, now time.Time) error {
	e := clean(Entry{Action: "refused", Detail: fmt.Sprintf("%d more within the hour", l.refused-manyRefusals), Outcome: "refused"}, now)
	if l.rest != "" {
		return write(k, l.restAt, l.rest, e)
	}
	key := newKey(now)
	at, err := l.add(k, now, key, e)
	if err == nil {
		l.rest, l.restAt = key, at
	}
	return err
}

// Keep empties what is too old, now and once a day, until ctx ends.
func (l *Log) Keep(ctx context.Context) {
	for {
		if err := l.Expire(); err != nil {
			fmt.Fprintln(l.out, "the audit log can't be tidied:", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(24 * time.Hour):
		}
	}
}

// Expire empties every ConfigMap whose newest entry is too old.
func (l *Log) Expire() error {
	k, now, err := l.open()
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.tidy(k, now)
}

func (l *Log) open() (kube.Cluster, time.Time, error) {
	k, err := cluster()
	k.Limit = l.Limit
	if err != nil {
		return k, time.Time{}, err
	}
	now, err := k.Time()
	return k, now, err
}

// add puts a new entry in the ring and says where. The lock is held to choose the place, not while the entry is written.
func (l *Log) add(k kube.Cluster, now time.Time, key string, e Entry) (int, error) {
	n := length(key, e)
	at, err := l.place(k, now, n)
	if err != nil {
		return 0, err
	}
	if err := write(k, at, key, e); err != nil {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.current == at && l.filled > 0 {
			l.filled-- // or a missing ConfigMap would be passed over after many tries
			l.held -= n
		}
		return 0, err
	}
	return at, nil
}

// length is what an entry takes of its ConfigMap.
func length(key string, e Entry) int {
	line, _ := json.Marshal(e) // only strings and a bool
	return len(key) + len(line)
}

// place chooses the ConfigMap for an entry of n bytes.
func (l *Log) place(k kube.Cluster, now time.Time, n int) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.loaded {
		if err := l.tidy(k, now); err != nil {
			return 0, err
		}
	}
	if l.filled >= size || l.held+n > roomy {
		next := (l.current + 1) % Ring
		// Not a JSON patch of /data: a ConfigMap that was never used has none.
		if err := patch(k, next, `{"data":null}`); err != nil {
			return 0, err
		}
		l.current, l.filled, l.held = next, 0, 0
	}
	l.filled++
	l.held += n
	return l.current, nil
}

// segment is one ConfigMap of the ring.
type segment struct {
	version string
	data    map[string]string
}

// tidy reads the ring, empties what is too old and, the first time, finds where it was. The lock is held.
func (l *Log) tidy(k kube.Cluster, now time.Time) error {
	ring, _, err := read(k)
	if err != nil {
		return err
	}
	current, old := plan(ring, now)
	if !l.loaded {
		l.current, l.filled, l.loaded = current, len(ring[current].data), true
		for key, line := range ring[current].data {
			l.held += len(key) + len(line)
		}
	}
	for _, i := range old {
		// With the version that was read: an entry that came in since stays.
		body, err := json.Marshal(map[string]any{"metadata": map[string]any{"resourceVersion": ring[i].version}, "data": nil})
		if err != nil {
			return err
		}
		if err := patch(k, i, string(body)); err != nil {
			if strings.Contains(err.Error(), "(Conflict)") {
				continue
			}
			return err
		}
		if i == l.current {
			l.filled, l.held = 0, 0
		}
	}
	return nil
}

// plan says where the ring goes on, which is where its newest entry is, and which ConfigMaps are too old.
func plan(ring []segment, now time.Time) (current int, old []int) {
	latest := ""
	for i, s := range ring {
		newest := ""
		for key := range s.data {
			if _, err := time.Parse(stamp, key[:min(len(key), len(stamp))]); err == nil {
				newest = max(newest, key)
			}
		}
		if newest == "" {
			continue // nothing that says how old it is
		}
		if newest > latest {
			current, latest = i, newest
		}
		if at, err := time.Parse(stamp, newest[:len(stamp)]); err == nil && now.Sub(at) > maxAge {
			old = append(old, i)
		}
	}
	return current, old
}

// read gives the whole ring, by name: a list would take a right on every ConfigMap. found counts those that are there.
func read(k kube.Cluster) (ring []segment, found int, err error) {
	args := []string{"get", "-o", "json", "--ignore-not-found", "configmap"}
	for i := range Ring {
		args = append(args, Name(i))
	}
	out, err := k.Run(nil, args...)
	ring = make([]segment, Ring)
	if err != nil || strings.TrimSpace(out) == "" {
		return ring, 0, err
	}
	var list struct {
		Items []struct {
			Metadata struct{ Name, ResourceVersion string }
			Data     map[string]string
		}
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return ring, 0, err
	}
	for _, item := range list.Items {
		for i := range ring {
			if item.Metadata.Name == Name(i) {
				ring[i] = segment{item.Metadata.ResourceVersion, item.Data}
				found++
			}
		}
	}
	return ring, found, nil
}

// Read gives the entries, newest first, and how many can't be read.
func Read(k kube.Cluster) (entries []Entry, unreadable int, err error) {
	ring, found, err := read(k.In(namespace))
	if err != nil {
		return nil, 0, err
	}
	if found == 0 {
		return nil, 0, errors.New("there is no audit log in the cluster; install the platform")
	}
	all := map[string]string{}
	for _, s := range ring {
		maps.Copy(all, s.data)
	}
	for _, key := range slices.Backward(slices.Sorted(maps.Keys(all))) {
		var e Entry
		if json.Unmarshal([]byte(all[key]), &e) != nil || e.Action == "" {
			unreadable++
			continue
		}
		entries = append(entries, e)
	}
	return entries, unreadable, nil
}

func write(k kube.Cluster, at int, key string, e Entry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	// A merge patch adds a key without the others: two of them never lose each other's entry.
	body, err := json.Marshal(map[string]any{"data": map[string]string{key: string(line)}})
	if err != nil {
		return err
	}
	return patch(k, at, string(body))
}

func patch(k kube.Cluster, at int, body string) error {
	_, err := k.Run(nil, "patch", "configmap", Name(at), "--type=merge", "-p", body)
	if err != nil && strings.Contains(err.Error(), "(NotFound)") {
		return fmt.Errorf("the ConfigMap %s is missing in %s; install the platform again", Name(at), namespace)
	}
	return err
}

// newKey sorts by time, and is different for two entries of the same millisecond.
func newKey(now time.Time) string {
	var b [2]byte
	_, _ = rand.Read(b[:]) // it never fails
	return fmt.Sprintf("%s-%x", now.UTC().Format(stamp), b)
}

// clean stamps the entry, and keeps a name from making a second line or a colour in a terminal.
func clean(e Entry, now time.Time) Entry {
	e.At = now.UTC().Format("2006-01-02T15:04:05.000Z")
	e.Who, e.ID, e.Env, e.Team = kube.OneLine(e.Who, nameSize), kube.OneLine(e.ID, nameSize), kube.OneLine(e.Env, nameSize), kube.OneLine(e.Team, nameSize)
	e.What, e.Detail = kube.OneLine(e.What, e.room(60)), kube.OneLine(e.Detail, 100)
	return e
}

func (l *Log) print(e Entry) {
	_ = json.NewEncoder(l.out).Encode(struct {
		Log string `json:"log"`
		Entry
	}{"audit", e})
}
