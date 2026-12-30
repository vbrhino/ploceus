package backup

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

var noon = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// copying is a copier on a folder of its own, against everything() with failing calls.
func copying(t *testing.T, failing string) (c *copier, calls func() string) {
	t.Helper()
	calls = fake(t, everything(), failing)
	return newCopier(kube.Cluster{}, "v1", t.TempDir(), io.Discard), calls
}

func names(t *testing.T, dir string) (all []string) {
	t.Helper()
	copies, err := Copies(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range copies {
		all = append(all, c.Name)
	}
	return all
}

func leave(t *testing.T, dir string, files ...string) {
	t.Helper()
	for _, name := range files {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte("old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if IsCopy(name) {
			if err := os.Chtimes(file, stampOf(name), stampOf(name)); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func stampOf(name string) time.Time {
	at, _ := time.Parse(stampForm, name[:len(stampForm)])
	return at
}

// patches are the writes of the note.
func patches(calls string) (all []string) {
	for _, line := range strings.Split(calls, "\n") {
		if strings.Contains(line, "patch configmap "+CopiesNote+" ") {
			all = append(all, line)
		}
	}
	return all
}

// Catches: a file every round, or one for another time or version alone; a change that makes none; a copy that others
// may read; a call that takes the right to create.
func TestACopyOnlyWhenSomethingChanged(t *testing.T) {
	c, calls := copying(t, "")
	c.round(noon)
	first := names(t, c.dir)
	if !slices.Equal(first, []string{"2026-12-01T12-00-00Z.yaml"}) {
		t.Fatal(first, c.note.problem)
	}
	file := filepath.Join(c.dir, first[0])
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0o600 || !info.ModTime().Equal(noon) {
		t.Error(info.Mode(), info.ModTime(), err)
	}
	text, err := ReadCopy(c.dir, first[0])
	if err != nil {
		t.Fatal(err)
	}
	older := strings.Replace(string(text), "  made: ", "  made: \"2001-01-01T00:00:00Z\" # ", 1)
	if older == string(text) {
		t.Fatal("no time in the copy")
	}
	if err := os.WriteFile(file, []byte(older), 0o600); err != nil {
		t.Fatal(err)
	}
	c.build = "v2"
	c.round(noon.Add(copyEvery))
	if got := names(t, c.dir); !slices.Equal(got, first) {
		t.Error("a copy without a change:", got)
	}
	changed := everything()
	changed.catalog["more"] = "repository: https://git.example/more\n"
	fake(t, changed, "")
	c.round(noon.Add(2 * copyEvery))
	if got := names(t, c.dir); len(got) != 2 || got[0] != "2026-12-01T12-01-00Z.yaml" || c.note.last != got[0] {
		t.Error(got, c.note)
	}
	if strings.Contains(calls(), "create ") {
		t.Error("it creates something:", calls())
	}
}

// Catches: a key of the catalog that looks like a line of the head passed over, so that its change makes no copy.
func TestOnlyTheHeadCountsForNothing(t *testing.T) {
	const form = "backup:\n  list: a\n  made: %\n  ploceus: %\ncatalog:\n  made: x\n  ploceus: y\n"
	of := func(made, build string) []byte {
		return []byte(strings.Replace(strings.Replace(form, "%", made, 1), "%", build, 1))
	}
	if bare(of("1", "v1")) != bare(of("2", "v2")) {
		t.Error("the head counts")
	}
	for _, other := range []string{"  made: z\n", "  ploceus: z\n"} {
		key, _, _ := strings.Cut(other, "z")
		changed := strings.Replace(string(of("1", "v1")), "catalog:\n", "catalog:\n"+key+"z2\n", 1)
		if bare([]byte(changed)) == bare(of("1", "v1")) {
			t.Errorf("%q of the catalog counts for nothing", other)
		}
	}
}

func at(day, hour int) string {
	return time.Date(2026, 1, day, hour, 0, 0, 0, time.UTC).Format(stampForm) + ".yaml"
}

func part(day, hour int) string { return strings.TrimSuffix(at(day, hour), ".yaml") + incomplete }

// Catches: a day that loses its last copy to newer ones of another day; more or fewer than 14 days and 10 newest; days
// counted by the calendar, so that days without a copy take places; incomplete ones that push out complete ones.
func TestWhatStays(t *testing.T) {
	var twelveOfADay, twentyDays, gaps, parts []string
	for hour := range 12 {
		twelveOfADay = append(twelveOfADay, at(1, hour))
	}
	for day := 1; day <= 20; day++ {
		twentyDays = append(twentyDays, at(day, 8), at(day, 9))
		parts = append(parts, part(day+1, 1))
	}
	for i := range 16 {
		gaps = append(gaps, at(1+2*i, 8))
	}
	var lostOfTwenty []string
	for day := 1; day <= 20; day++ {
		if day <= 15 {
			lostOfTwenty = append(lostOfTwenty, at(day, 8))
		}
		if day <= 6 {
			lostOfTwenty = append(lostOfTwenty, at(day, 9))
		}
	}
	for name, c := range map[string]struct{ there, gone []string }{
		"nothing":                                {},
		"several a day":                          {twelveOfADay, []string{at(1, 0), at(1, 1)}},
		"twenty days, two a day":                 {twentyDays, lostOfTwenty},
		"days without one":                       {gaps, []string{at(1, 8), at(3, 8)}},
		"incomplete ones alone":                  {parts[:5], parts[:2]},
		"incomplete ones newer than all":         {append([]string{at(1, 1), at(1, 2)}, parts...), parts[:17]},
		"incomplete ones between the other ones": {append([]string{part(1, 3), part(2, 4)}, twentyDays...), lostOfTwenty},
	} {
		var there []Copy // each written when its name says
		for _, name := range c.there {
			there = append(there, Copy{Name: name, Written: stampOf(name)})
		}
		got := surplus(there)
		slices.Sort(got)
		want := slices.Sorted(slices.Values(c.gone))
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}

// Catches: a clock that went back, so that the new copy counts as old: another one every round, and good ones removed.
func TestTheClockThatWentBack(t *testing.T) {
	c, _ := copying(t, "")
	ahead := "2027-06-01T00-00-00Z.yaml"
	leave(t, c.dir, ahead)
	c.round(noon)
	c.round(noon.Add(copyEvery))
	want := []string{"2027-06-01T00-00-01Z.yaml", ahead}
	if got := names(t, c.dir); !slices.Equal(got, want) {
		t.Error(got)
	}
}

// Catches: after a clock that was ahead, days taken from the names, which stay ahead: then only the copies of the last
// day are left.
func TestDaysAfterAClockThatWasAhead(t *testing.T) {
	c, _ := copying(t, "")
	ahead := time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC)
	leave(t, c.dir, ahead.Format(stampForm)+".yaml")
	var lastOfDay []string
	for day := range 5 {
		for change := range 12 {
			changed := everything()
			changed.catalog["more"] = fmt.Sprintf("repository: https://git.example/%d-%d\n", day, change)
			fake(t, changed, "")
			c.round(noon.AddDate(0, 0, day).Add(time.Duration(change) * time.Hour))
		}
		lastOfDay = append(lastOfDay, c.note.last)
	}
	got := names(t, c.dir)
	for day, name := range lastOfDay {
		if !slices.Contains(got, name) {
			t.Errorf("the last copy of day %d is gone: %s, there %v", day+1, name, got)
		}
	}
}

// Catches: a folder whose files were copied, so that all have the time of the copying, losing its days.
func TestTheDayOfAFileThatLostItsTime(t *testing.T) {
	var copies []Copy
	var want []string
	for day := 1; day <= 2; day++ {
		for hour := range 11 {
			copies = append(copies, Copy{Name: at(day, hour), Written: noon})
		}
	}
	want = []string{at(1, 0), at(1, 1), at(1, 2), at(1, 3), at(1, 4), at(1, 5), at(1, 6), at(1, 7), at(1, 8), at(1, 9), at(2, 0)}
	got := surplus(copies)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Error(got)
	}
}

// Catches: a name that is there already written over, or a folder of that name that stops all copies.
func TestANameThatIsTaken(t *testing.T) {
	c, _ := copying(t, "")
	if err := os.Mkdir(filepath.Join(c.dir, "2026-12-01T12-00-00Z.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}
	c.round(noon)
	if got := names(t, c.dir); !slices.Equal(got, []string{"2026-12-01T12-00-01Z.yaml"}) {
		t.Error(got, c.note.problem)
	}
}

// Catches: what a kill left between writing and renaming listed as a copy, or in the way of the next one; a file of
// somebody else listed or removed.
func TestOnlyCopiesAreListed(t *testing.T) {
	c, _ := copying(t, "")
	others := []string{writing, "notes.txt", "2026-12-01T12-00-00Z.yaml.bak", "x2026-12-01T12-00-00Z.yaml", "2026-99-99T99-99-99Z.yaml"}
	leave(t, c.dir, others...)
	if got := names(t, c.dir); got != nil {
		t.Error(got)
	}
	c.round(noon)
	if got := names(t, c.dir); len(got) != 1 {
		t.Error(got, c.note.problem)
	}
	for _, name := range others[1:] {
		if _, err := os.Stat(filepath.Join(c.dir, name)); err != nil {
			t.Error(err)
		}
	}
}

// Catches: copies that are too many left, or removed before the new one is there.
func TestOldCopiesGoAfterANewOne(t *testing.T) {
	c, _ := copying(t, "")
	for hour := range 12 {
		leave(t, c.dir, at(1, hour))
	}
	c.round(noon)
	got := names(t, c.dir)
	// The new one and the 9 before it, which have the last of the first day.
	if len(got) != 10 || got[0] != "2026-12-01T12-00-00Z.yaml" || got[9] != at(1, 3) {
		t.Error(len(got), got)
	}
}

// Catches: a copy that can't be written and takes an old one with it, or says nothing.
func TestACopyThatCantBeWritten(t *testing.T) {
	c, calls := copying(t, "")
	var there []string
	for hour := range 12 {
		there = append(there, at(1, hour))
	}
	leave(t, c.dir, there...)
	// Not to be removed and not to be written, by whoever runs the test.
	if err := os.MkdirAll(filepath.Join(c.dir, writing, "full"), 0o700); err != nil {
		t.Fatal(err)
	}
	c.round(noon)
	if got := names(t, c.dir); len(got) != 12 {
		t.Error(got)
	}
	said := patches(calls())
	if len(said) != 1 || !strings.Contains(said[0], `"problem":"a copy can't be written, those before stay: `) || strings.Contains(said[0], `"checked"`) {
		t.Error(said)
	}
}

// Catches: a note written at every round; a problem that isn't written at once, or stays when all is well again.
func TestTheNoteIsNotWrittenEveryRound(t *testing.T) {
	c, calls := copying(t, "")
	for i := range 41 { // twenty minutes
		c.round(noon.Add(time.Duration(i) * copyEvery))
	}
	said := patches(calls())
	if len(said) != 3 {
		t.Fatal(len(said), said)
	}
	for _, part := range []string{`"checked":"2026-12-01T12:00:00Z"`, `"last":"2026-12-01T12-00-00Z.yaml"`, `"problem":""`} {
		if !strings.Contains(said[0], part) {
			t.Error(part, said[0])
		}
	}
	if !strings.Contains(said[2], `"checked":"2026-12-01T12:20:00Z"`) {
		t.Error(said[2])
	}
}

// Catches: a note that can't be written and stops the copies, or isn't tried again.
func TestCopiesGoOnWithoutTheNote(t *testing.T) {
	c, calls := copying(t, "patch configmap "+CopiesNote)
	c.round(noon)
	c.round(noon.Add(copyEvery))
	if len(names(t, c.dir)) != 1 || len(patches(calls())) != 2 {
		t.Error(names(t, c.dir), patches(calls()))
	}
}

// Catches: a copy or a removal when a read failed; the error of kubectl in the note, which quotes what it read; a time of
// checking that moves.
func TestAReadThatFails(t *testing.T) {
	c, calls := copying(t, "metadata.name=ploceus-repos")
	var there []string
	for hour := range 12 {
		there = append(there, at(1, hour))
	}
	leave(t, c.dir, there...)
	c.round(noon)
	if got := names(t, c.dir); len(got) != 12 {
		t.Error(got)
	}
	said := patches(calls())
	if len(said) != 1 || !strings.Contains(said[0], `"problem":"no copy can be made: the account of the pod has no right to it: upgrade the chart"`) ||
		!strings.Contains(said[0], `"last":"`+at(1, 11)+`"`) || strings.Contains(said[0], "Forbidden") || strings.Contains(said[0], `"checked"`) {
		t.Error(said)
	}
}

// Catches: an incomplete copy that looks complete, or one that says nothing; what is missing, with names, in the note.
func TestAnIncompleteCopy(t *testing.T) {
	broken := everything()
	broken.catalog["bad"] = "nonsense: SECRETMARK\n"
	calls := fake(t, broken, "")
	c := newCopier(kube.Cluster{}, "v1", t.TempDir(), io.Discard)
	c.round(noon)
	c.round(noon.Add(copyEvery))
	if got := names(t, c.dir); !slices.Equal(got, []string{"2026-12-01T12-00-00Z" + incomplete}) {
		t.Error(got)
	}
	said := patches(calls())
	if len(said) != 1 || !strings.Contains(said[0], `"problem":"the last copy is not complete, 1 left out: ploceus backup names them"`) ||
		!strings.Contains(said[0], `"checked"`) {
		t.Error(said)
	}
}

// Catches: a path as a name, a file that isn't there, a copy that is cut off handed out.
func TestReadCopy(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "copies")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	whole := "backup: {}\n" + foot
	const name, cut = "2026-12-01T12-00-00Z.yaml", "2026-12-01T12-00-01Z.yaml"
	for file, text := range map[string]string{filepath.Join(dir, name): whole, filepath.Join(dir, cut): "backup: {}\n", filepath.Join(root, "x"): whole} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := ReadCopy(dir, name); err != nil || string(got) != whole {
		t.Error(string(got), err)
	}
	for asked, want := range map[string]string{"../x": "there is no copy", "2026-12-02T12-00-00Z.yaml": "there is no copy", cut: "is cut off"} {
		if got, err := ReadCopy(dir, asked); err == nil || got != nil || !strings.Contains(err.Error(), want) {
			t.Error(asked, string(got), err)
		}
	}
}

// Catches: a hint to a command that can't show the cause, such as "ploceus backup" for a note that can't be written or
// a read that only the pod can't do; the text of kubectl passed on.
func TestWhatAFailedCallSays(t *testing.T) {
	for _, one := range []struct{ said, write, read string }{
		{"Error from server (NotFound): SECRETMARK", "it isn't there: an upgrade of the chart makes it again", "unless only the pod"},
		{"Error from server (Forbidden): SECRETMARK", "has no right to it", "has no right to it"},
		{"Unable to connect: SECRETMARK", "get configmap ploceus-copies shows whether it is there", "unless only the pod"},
	} {
		for failing, want := range map[string]string{"patch configmap " + CopiesNote: one.write, "metadata.name=ploceus-repos": one.read} {
			var log strings.Builder
			c, _ := copying(t, "")
			c.log = &log
			breakCall(t, failing, one.said)
			c.round(noon)
			if !strings.Contains(log.String(), want) || strings.Contains(log.String(), "SECRETMARK") {
				t.Errorf("%s, %s: %q", failing, one.said, log.String())
			}
		}
	}
}

// breakCall makes the calls of the faked kubectl that hold failing fail with said.
func breakCall(t *testing.T, failing, said string) {
	t.Helper()
	real, err := exec.LookPath("kubectl")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in *\"" + failing + "\"*) echo '" + strings.ReplaceAll(said, "'", "") + "' >&2; exit 1;; esac\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}
