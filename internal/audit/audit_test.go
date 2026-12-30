package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// TestMain makes the test program the fake kubectl too: a shell can't apply a merge patch.
func TestMain(m *testing.M) {
	if dir := os.Getenv("FAKE_KUBECTL"); dir != "" {
		kubetest.EndsWithin(2 * time.Minute)
		os.Exit(fakeKubectl(dir, os.Args[1:]))
	}
	os.Exit(kubetest.Run(m))
}

type object struct {
	Metadata struct {
		Name            string `json:"name"`
		ResourceVersion string `json:"resourceVersion"`
	} `json:"metadata"`
	Data map[string]string `json:"data,omitempty"`
}

var validKey = regexp.MustCompile(`^[-._a-zA-Z0-9]+$`)

// fakeKubectl keeps each ConfigMap in a file of dir, and refuses what the real one refuses.
func fakeKubectl(dir string, args []string) int {
	line := strings.Join(args, " ")
	file, err := os.OpenFile(filepath.Join(dir, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 2
	}
	fmt.Fprintln(file, line)
	// One call at a time, as writes to the API server never lose each other. The lock ends with this program.
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		return 2
	}
	fail := func(text string) int { fmt.Fprintln(os.Stderr, text); return 1 }
	if strings.Contains(line, "config view") {
		fmt.Print("https://127.0.0.1:1")
		return 0
	}
	i := slices.Index(args, "configmap")
	if i < 0 || !strings.Contains(line, "-n ploceus-system ") {
		return fail("unknown call " + line)
	}
	switch args[i-1] {
	case "--ignore-not-found":
		var list struct {
			Items []object `json:"items"`
		}
		for _, name := range args[i+1:] {
			if o, ok := load(dir, name); ok {
				if _, err := os.Stat(filepath.Join(dir, "race")); err == nil {
					o.Metadata.ResourceVersion = "0" // as if it changed right after
				}
				list.Items = append(list.Items, o)
			}
		}
		_ = json.NewEncoder(os.Stdout).Encode(list)
		return 0
	case "patch":
		o, ok := load(dir, args[i+1])
		if !ok {
			return fail(`Error from server (NotFound): configmaps "` + args[i+1] + `" not found`)
		}
		var p struct {
			Metadata struct{ ResourceVersion string }
			Data     map[string]*string
		}
		var raw map[string]json.RawMessage
		if args[i+2] != "--type=merge" || args[i+3] != "-p" || json.Unmarshal([]byte(args[i+4]), &p) != nil || json.Unmarshal([]byte(args[i+4]), &raw) != nil {
			return fail("unknown patch " + line)
		}
		if v := p.Metadata.ResourceVersion; v != "" && v != o.Metadata.ResourceVersion {
			return fail("Error from server (Conflict): the object has been modified")
		}
		if string(raw["data"]) == "null" {
			o.Data = nil
		}
		for key, value := range p.Data {
			if !validKey.MatchString(key) {
				return fail("invalid key " + key)
			}
			if value == nil { // as a merge patch does with null
				delete(o.Data, key)
				continue
			}
			if o.Data == nil {
				o.Data = map[string]string{}
			}
			o.Data[key] = *value
		}
		n, _ := strconv.Atoi(o.Metadata.ResourceVersion)
		o.Metadata.ResourceVersion = strconv.Itoa(n + 1)
		save(dir, o)
		return 0
	}
	return fail("unknown call " + line)
}

func load(dir, name string) (o object, ok bool) {
	raw, err := os.ReadFile(filepath.Join(dir, name+".json"))
	return o, err == nil && json.Unmarshal(raw, &o) == nil
}

func save(dir string, o object) {
	raw, _ := json.Marshal(o)
	_ = os.WriteFile(filepath.Join(dir, o.Metadata.Name+".json"), raw, 0o600)
}

type ring struct {
	t   *testing.T
	dir string
}

// installed is a fake cluster with the empty ring of a new installation, and nothing else that can be started.
func installed(t *testing.T) ring {
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"kubectl": "#!/bin/sh\nGORACE=atexit_sleep_ms=0 FAKE_KUBECTL='" + dir + "' exec '" + self + "' \"$@\"\n",
		"helm": "#!/bin/sh\nexit 1\n", "docker": "#!/bin/sh\nexit 1\n", "admin.yaml": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	for i := range Ring {
		var o object
		o.Metadata.Name, o.Metadata.ResourceVersion = Name(i), "1"
		save(dir, o)
	}
	return ring{t, dir}
}

// fill gives a ConfigMap n entries of the given age.
func (r ring) fill(i, n int, age time.Duration) {
	o, _ := load(r.dir, Name(i))
	if o.Data == nil {
		o.Data = map[string]string{}
	}
	at := time.Now().Add(-age)
	for j := range n {
		o.Data[fmt.Sprintf("%s-%d-%04d", at.UTC().Format(stamp), i, j)] = `{"action":"old","outcome":"done"}`
	}
	save(r.dir, o)
}

func (r ring) entries(i int) int {
	o, _ := load(r.dir, Name(i))
	return len(o.Data)
}

func (r ring) calls() string {
	raw, _ := os.ReadFile(filepath.Join(r.dir, "calls"))
	return string(raw)
}

func begin(t *testing.T, l *Log) string {
	t.Helper()
	key, err := l.Begin(Entry{Who: "bea", Action: "sleep", Env: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func admin(t *testing.T) kube.Cluster {
	t.Helper()
	k, err := kube.Admin()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// Catches: the server asking for the time by a trial create, which it may not, so that every change is refused; or a
// call without a time limit that holds a change for ever.
func TestWritingTheLogStartsNoCreate(t *testing.T) {
	r := installed(t)
	l := New(io.Discard)
	l.End(begin(t, l), Entry{Action: "sleep", Outcome: "done"})
	l.Refused(Entry{Action: "sleep"})
	for _, call := range strings.Split(strings.TrimSpace(r.calls()), "\n") {
		if strings.Contains(call, " create ") || !strings.HasPrefix(call, "--request-timeout=") && !strings.Contains(call, "config view") {
			t.Errorf("call %s", call)
		}
	}
}

// Catches: a second entry for the end of one, or an end that is lost.
func TestTheEndStandsOnTheEntryOfTheBeginning(t *testing.T) {
	installed(t)
	var out strings.Builder
	l := New(&out)
	key := begin(t, l)
	l.End(key, Entry{Who: "bea\n\x1b[31m", Action: "sleep", Env: "alpha", Outcome: "done"})
	got, unreadable, err := Read(admin(t))
	if err != nil || unreadable != 0 || len(got) != 1 || got[0].Outcome != "done" || got[0].Who != "bea [31m" {
		t.Errorf("%+v, %d, %v", got, unreadable, err)
	}
	// Catches: nothing for the cluster that collects the output of the server.
	if strings.Count(out.String(), `{"log":"audit",`) != 2 || !strings.Contains(out.String(), `"checked":false`) {
		t.Errorf("output %q", out.String())
	}
}

// Catches: a sign-in that takes a place in the ring, where strangers push the changes out, or a name from the provider
// that writes a terminal.
func TestANoteGoesToTheOutputOnly(t *testing.T) {
	r := installed(t)
	var out strings.Builder
	New(&out).Note(Entry{Who: "eve\n\x1b[31m", ID: "k", Action: "session", Outcome: "refused"})
	if r.calls() != "" || !strings.Contains(out.String(), `"who":"eve [31m","id":"k"`) {
		t.Errorf("calls %q, output %q", r.calls(), out.String())
	}
}

// Catches: a ring that grows until the API server refuses it; or a first step to a ConfigMap that was never used, or from
// the last to the first, that fails, after which nothing could be changed.
func TestTheRingHasALimit(t *testing.T) {
	for _, full := range []int{0, Ring - 1} {
		r := installed(t)
		next := (full + 1) % Ring
		if full > 0 {
			r.fill(next, size, 48*time.Hour) // the oldest, which goes
		}
		r.fill(full, size-1, time.Hour)
		l := New(io.Discard)
		for range 3 {
			begin(t, l)
		}
		if r.entries(full) != size || r.entries(next) != 2 {
			t.Errorf("from %d: %d, then %d", full, r.entries(full), r.entries(next))
		}
	}
}

// Catches: the end written to the ConfigMap that the ring has moved on to, so that the change stands twice.
func TestTheEndFindsItsEntryAfterTheRingMovedOn(t *testing.T) {
	r := installed(t)
	r.fill(0, size-1, time.Hour)
	l := New(io.Discard)
	first := begin(t, l)
	begin(t, l)
	l.End(first, Entry{Action: "sleep", Outcome: "done"})
	o, _ := load(r.dir, Name(0))
	_, key, _ := strings.Cut(first, "/")
	if !strings.Contains(o.Data[key], `"done"`) || r.entries(0) != size || r.entries(1) != 1 {
		t.Errorf("%q, %d and %d entries", o.Data[key], r.entries(0), r.entries(1))
	}
}

// Catches: changes at the same time that move the ring on together, or pass its limit.
func TestChangesAtTheSameTime(t *testing.T) {
	r := installed(t)
	r.fill(0, size-5, time.Hour)
	l := New(io.Discard)
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if _, err := l.Begin(Entry{Action: "sleep"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if r.entries(0) != size || r.entries(1) != 7 {
		t.Errorf("%d and %d entries", r.entries(0), r.entries(1))
	}
}

// Catches: a long name in a request that fills a ConfigMap before its 500 entries, after which nothing can be changed.
func TestALongFieldIsCut(t *testing.T) {
	installed(t)
	l := New(io.Discard)
	long := strings.Repeat("x", 60000)
	if _, err := l.Begin(Entry{Who: long, Action: "wake", Env: long, Team: long, What: long, Detail: long}); err != nil {
		t.Fatal(err)
	}
	got, _, err := Read(admin(t))
	if err != nil || len(got) != 1 || len(got[0].Who) > 40 || len(got[0].Env) > 40 || len(got[0].Team) > 40 || len(got[0].What) > 60 || len(got[0].Detail) > 100 {
		t.Errorf("%v, %+v", err, got)
	}
}

// Catches: a server that empties what is too old only after its first day.
func TestOldEntriesGoWhenTheServerStarts(t *testing.T) {
	r := installed(t)
	r.fill(1, 2, 91*24*time.Hour)
	ctx, stop := context.WithCancel(context.Background())
	stop() // one round
	New(io.Discard).Keep(ctx)
	if r.entries(1) != 0 {
		t.Errorf("%d left", r.entries(1))
	}
}

// Catches: a restart that writes over the newest entries, or starts anew, also when it was stopped right after emptying.
func TestARestartGoesOnWhereItWas(t *testing.T) {
	for name, c := range map[string]struct {
		filled map[int]int // ConfigMap -> entries; a higher number is newer
		goes   int
	}{
		"empty ring":      {nil, 0},
		"halfway":         {map[int]int{2: size, 3: 7}, 3},
		"emptied halfway": {map[int]int{3: size}, 4},
	} {
		r := installed(t)
		for i, n := range c.filled {
			r.fill(i, n, time.Duration(Ring-i)*time.Hour)
		}
		before := r.entries(c.goes) % size
		begin(t, New(io.Discard))
		if got := r.entries(c.goes); got != before+1 {
			t.Errorf("%s: %d entries in %d", name, got, c.goes)
		}
	}
}

// Catches: names kept for ever; recent entries that go with old ones; or an entry that came in while the old ones were
// being looked at, and is emptied with them.
func TestOldEntriesGo(t *testing.T) {
	r := installed(t)
	const day = 24 * time.Hour
	r.fill(1, 2, 91*day)
	r.fill(2, 2, 89*day)
	r.fill(3, 2, 91*day)
	r.fill(3, 1, day)
	if err := os.WriteFile(filepath.Join(r.dir, "race"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l := New(io.Discard)
	if err := l.Expire(); err != nil || r.entries(1) != 2 {
		t.Fatalf("changed meanwhile: %v, %d left", err, r.entries(1))
	}
	_ = os.Remove(filepath.Join(r.dir, "race"))
	if err := l.Expire(); err != nil {
		t.Fatal(err)
	}
	if got := []int{r.entries(1), r.entries(2), r.entries(3)}; !slices.Equal(got, []int{0, 2, 3}) {
		t.Errorf("left %v", got)
	}
}

// Catches: somebody who may do nothing pushing the traces of others out of the ring.
func TestManyRefusalsDontPushOutTheRest(t *testing.T) {
	r := installed(t)
	r.fill(1, 3, 48*time.Hour) // the oldest entries of others
	r.fill(0, size-manyRefusals-2, time.Hour)
	before := r.entries(0)
	var out strings.Builder
	l := New(&out)
	refuse := func(n int) {
		for range n {
			l.Refused(Entry{Who: "mallory", Action: "delete", Env: "alpha"})
		}
	}
	refuse(manyRefusals + 5)
	o, _ := load(r.dir, Name(0))
	counted := slices.DeleteFunc(slices.Collect(maps.Values(o.Data)), func(line string) bool { return !strings.Contains(line, `"5 more within the hour"`) })
	if len(o.Data) != before+manyRefusals+1 || r.entries(1) != 3 || len(counted) != 1 || strings.Count(out.String(), "mallory") != manyRefusals+5 {
		t.Errorf("%d entries, %d of others, counted %q", len(o.Data), r.entries(1), counted)
	}
	l.since = l.since.Add(-time.Hour)
	refuse(1)
	if r.entries(0) != before+manyRefusals+2 {
		t.Errorf("an hour later: %d", r.entries(0))
	}
}

// Catches: a part of the ring that was deleted passed over in silence, or an error that doesn't say what to do.
func TestAMissingPartOfTheRingSaysWhatToDo(t *testing.T) {
	r := installed(t)
	if err := os.Remove(filepath.Join(r.dir, Name(1)+".json")); err != nil {
		t.Fatal(err)
	}
	r.fill(0, size, time.Hour)
	l := New(io.Discard)
	for range 2 {
		if _, err := l.Begin(Entry{Action: "sleep"}); err == nil || !strings.Contains(err.Error(), "ploceus-audit-1 is missing in ploceus-system; install the platform again") {
			t.Errorf("%v", err)
		}
	}
}

// Catches: one damaged entry, written by hand, that hides all others; or the oldest shown first.
func TestReadingSkipsWhatItCantRead(t *testing.T) {
	r := installed(t)
	r.fill(5, 1, 2*time.Hour)
	o, _ := load(r.dir, Name(2))
	o.Data = map[string]string{"20990101T000000.000Z-ffff": `{"action":"new"}`, "note": "by hand"}
	save(r.dir, o)
	got, unreadable, err := Read(admin(t))
	if err != nil || unreadable != 1 || len(got) != 2 || got[0].Action != "new" || got[1].Action != "old" {
		t.Errorf("%+v, %d, %v", got, unreadable, err)
	}
}

// Catches: a stranger who fills the output with sign-ins, or a flood of which nobody learns how large it was, that hides
// the lines of another kind, those of who has a session, or the next minute.
func TestWhatStrangersCauseIsCountedInTheOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out locked // the summaries of the kinds come at the same moment
		l := New(&out)
		note := func(n int, action, outcome string) {
			for range n {
				l.Note(Entry{Action: action, Outcome: outcome})
			}
		}
		lines := func(action, outcome string) int {
			return len(regexp.MustCompile(`"action":"`+action+`",.*"outcome":"`+outcome+`"`).FindAllString(out.String(), -1))
		}
		note(20, "login", "asked")
		note(20, "session", "failed")
		note(20, "session", "refused")
		note(20, "session", "done")
		note(20, "signout", "done")
		note(20, "change", "refused")
		got := []int{lines("login", "asked"), lines("session", "failed"), lines("session", "refused"), lines("session", "done"), lines("signout", "done"), lines("change", "refused")}
		if !slices.Equal(got, []int{10, 10, 10, 20, 20, 10}) {
			t.Errorf("at once: %v", got)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if lines("login", "asked") != 11 || strings.Count(out.String(), `"detail":"10 more within the minute"`) != 4 {
			t.Errorf("when the minute ends: %s", out.String())
		}
		out.Reset()
		note(1, "login", "asked")
		time.Sleep(time.Minute)
		synctest.Wait()
		if lines("login", "asked") != 1 || strings.Count(out.String(), "\n") != 1 {
			t.Errorf("the next minute: %s", out.String())
		}
	})
}

// locked is an output that several write at once.
type locked struct {
	mu sync.Mutex
	strings.Builder
}

func (l *locked) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.Builder.Write(p)
}

func (l *locked) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.Builder.String()
}

func (l *locked) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.Builder.Reset()
}

// Catches: an entry that stays, or whose place isn't given back, so that the ring moves on and empties old entries for
// nothing; or a place given back in another ConfigMap than the one that lost it.
func TestAnEntryIsTakenOut(t *testing.T) {
	r := installed(t)
	r.fill(0, size-1, time.Hour)
	var out strings.Builder
	l := New(&out)
	drop := func(key string) {
		t.Helper()
		if err := l.Drop(key, Entry{Action: "approve", Outcome: "failed"}); err != nil {
			t.Fatal(err)
		}
	}
	drop(begin(t, l))
	second := begin(t, l)
	if r.entries(0) != size || r.entries(1) != 0 || !strings.Contains(out.String(), `"outcome":"failed"`) {
		t.Errorf("%d and %d entries, output %q", r.entries(0), r.entries(1), out.String())
	}
	begin(t, l) // the ring moves on
	drop(second)
	if r.entries(0) != size-1 || r.entries(1) != 1 || l.filled != 1 {
		t.Errorf("after the ring left: %d and %d entries, %d counted", r.entries(0), r.entries(1), l.filled)
	}
}

// Catches: an entry that couldn't be taken out taken for gone, so that it stays on "asked" for ever.
func TestAnEntryThatCantBeTakenOutSaysSo(t *testing.T) {
	r := installed(t)
	l := New(io.Discard)
	key := begin(t, l)
	if err := os.Remove(filepath.Join(r.dir, Name(0)+".json")); err != nil {
		t.Fatal(err)
	}
	if err := l.Drop(key, Entry{Action: "approve"}); err == nil || l.filled != 1 {
		t.Errorf("%v, %d counted", err, l.filled)
	}
}

// longest is the longest choice of repositories that a team can make.
func longest() string {
	var all []string
	for i := range 200 {
		all = append(all, fmt.Sprintf("%s%d/%s%03d", strings.Repeat("o", 38), i%10, strings.Repeat("r", 97), i))
	}
	return strings.Join(all, ", ")
}

// Catches: a choice of repositories that is cut in the ring, in the output or where it is shown, so that no entry says
// who was added at its end; and one that was refused, which anybody signed in can ask for, kept as long.
func TestAChoiceIsKeptWhole(t *testing.T) {
	installed(t)
	var out strings.Builder
	l := New(&out)
	what := longest()
	e := Entry{Who: "bea", Action: "catalog", Team: "blue", What: what}
	key, err := l.Begin(e)
	if err != nil {
		t.Fatal(err)
	}
	e.Outcome = "done"
	l.End(key, e)
	got, _, err := Read(admin(t))
	if err != nil || len(got) != 1 || got[0].What != what || got[0].Shown().What != what || strings.Count(out.String(), what) != 2 {
		t.Fatalf("%d entries, %v", len(got), err)
	}
	l.Refused(e)
	got, _, err = Read(admin(t))
	if err != nil || len(got) != 2 || len(got[0].What) > 60 || len(got[0].Shown().What) > 100 {
		t.Errorf("refused: %d entries, %v", len(got), err)
	}
}

// Catches: a clean-up whose entry names only the first of the repositories that it deploys again.
func TestTheRepositoriesOfACleanUpAreKeptWhole(t *testing.T) {
	installed(t)
	var names []string
	for i := range 50 {
		names = append(names, fmt.Sprintf("%s%02d", strings.Repeat("r", 38), i))
	}
	what := strings.Join(names, ", ")
	l := New(io.Discard)
	e := Entry{Who: "bea", Action: "clean", Env: "alpha", What: what}
	key, err := l.Begin(e)
	if err != nil {
		t.Fatal(err)
	}
	e.Outcome = "done"
	l.End(key, e)
	got, _, err := Read(admin(t))
	if err != nil || len(got) != 1 || got[0].What != what || got[0].Shown().What != what {
		t.Fatalf("%+v, %v", got, err)
	}
	l.Refused(e)
	got, _, err = Read(admin(t))
	if err != nil || len(got) != 2 || len(got[0].What) > 60 {
		t.Errorf("refused: %+v, %v", got, err)
	}
}

// Catches: long entries that fill a ConfigMap over what the API server takes, after which nothing could be changed; also
// after a start of the server, which finds the part half full.
func TestLongEntriesMoveTheRingOn(t *testing.T) {
	r := installed(t)
	e := Entry{Who: "bea", Action: "catalog", What: longest()}
	for range 2 { // two servers, one after the other
		l := New(io.Discard)
		for range 20 {
			if _, err := l.Begin(e); err != nil {
				t.Fatal(err)
			}
		}
	}
	all := 0
	for i := range Ring {
		o, _ := load(r.dir, Name(i))
		held := 0
		for key, line := range o.Data {
			held += len(key) + len(line)
		}
		all += len(o.Data)
		if held > roomy {
			t.Errorf("%s holds %d bytes", Name(i), held)
		}
	}
	if all != 40 || r.entries(0) < 20 || r.entries(1) == 0 {
		t.Errorf("%d entries, %d in the first part", all, r.entries(0))
	}
}
