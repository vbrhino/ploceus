package backup

// Copies of the backup on a volume of the cluster, which the pod "copies" makes by itself.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

const (
	// CopiesNamespace is where the pod of the copies and its note are.
	CopiesNamespace = platformNS
	// CopiesNote is the ConfigMap that says how the copies stand.
	CopiesNote = "ploceus-copies"

	copyEvery = 30 * time.Second
	noteEvery = 10 * time.Minute

	stampForm  = "2006-01-02T15-04-05Z"
	incomplete = ".incomplete.yaml"
	// writing is one name for every copy that is being written, so that what a kill left doesn't add up.
	writing = ".new"

	newestKept, daysKept, incompleteKept = 10, 14, 3
)

var copyName = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d-\d\d-\d\dZ(\.incomplete)?\.yaml$`)

// IsCopy says whether a name is that of a copy. Its time has to be one: the next name comes after it.
func IsCopy(name string) bool {
	if !copyName.MatchString(name) {
		return false
	}
	_, err := time.Parse(stampForm, name[:len(stampForm)])
	return err == nil
}

// Whole says whether a text has the last line of a backup.
func Whole(text []byte) bool { return bytes.HasSuffix(text, []byte("\n"+foot)) }

// Copy is a copy on the volume.
type Copy struct {
	Name    string
	Size    int64
	Written time.Time // that of its file
}

// Complete says whether nothing is missing in it.
func (c Copy) Complete() bool { return !strings.HasSuffix(c.Name, incomplete) }

// Day is that of the name, or that of the file when it is earlier: after a clock that was ahead, names stay ahead to
// keep their order. The name counts for a file that was copied and lost its time.
func (c Copy) Day() string {
	return min(c.Name[:len(time.DateOnly)], c.Written.UTC().Format(time.DateOnly))
}

// Copies gives the copies in a folder, the newest first. Anything else there is passed over.
func Copies(dir string) ([]Copy, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var all []Copy
	for _, e := range entries {
		if !e.Type().IsRegular() || !IsCopy(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return nil, err
		}
		all = append(all, Copy{Name: e.Name(), Size: info.Size(), Written: info.ModTime().UTC()})
	}
	slices.SortFunc(all, func(a, b Copy) int { return strings.Compare(b.Name, a.Name) })
	return all, nil
}

// ReadCopy gives one copy, whole or an error.
func ReadCopy(dir, name string) ([]byte, error) {
	gone := fmt.Errorf("there is no copy %q", name)
	if !IsCopy(name) {
		return nil, gone
	}
	file := filepath.Join(dir, name)
	info, err := os.Lstat(file)
	if errors.Is(err, fs.ErrNotExist) || err == nil && !info.Mode().IsRegular() {
		return nil, gone
	}
	if err != nil {
		return nil, err
	}
	text, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if !Whole(text) {
		return nil, fmt.Errorf("copy %s is cut off", name)
	}
	return text, nil
}

// surplus gives the copies that don't stay: of the complete ones all but the newest and the last of each of the latest
// days that have one, of the others all but the newest.
func surplus(copies []Copy) []string {
	newestFirst := slices.Clone(copies)
	slices.SortFunc(newestFirst, func(a, b Copy) int { return strings.Compare(b.Name, a.Name) })
	lastOf := map[string]string{} // the last complete copy of every day
	for _, c := range newestFirst {
		if c.Complete() && lastOf[c.Day()] == "" {
			lastOf[c.Day()] = c.Name
		}
	}
	days := slices.Sorted(maps.Keys(lastOf))
	stays := map[string]bool{}
	for _, day := range days[max(0, len(days)-daysKept):] {
		stays[lastOf[day]] = true
	}
	var gone []string
	full, part := 0, 0
	for _, c := range newestFirst {
		if !c.Complete() {
			if part++; part > incompleteKept {
				gone = append(gone, c.Name)
			}
			continue
		}
		if full++; full > newestKept && !stays[c.Name] {
			gone = append(gone, c.Name)
		}
	}
	return gone
}

// bare is a backup without what says when it was made and by which version.
func bare(text []byte) string {
	var kept []string
	head := false
	for _, line := range strings.Split(string(text), "\n") {
		if !strings.HasPrefix(line, " ") {
			head = line == "backup:"
		}
		if head && (strings.HasPrefix(line, "  made: ") || strings.HasPrefix(line, "  ploceus: ")) {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// nextName names a copy after the newest one, also when the clock went back: by an older name it would count as old, and
// every round would write another.
func nextName(dir string, now time.Time, there []Copy, complete bool) string {
	at := now.UTC().Truncate(time.Second)
	if len(there) > 0 {
		newest, _ := time.Parse(stampForm, there[0].Name[:len(stampForm)]) // a copy has a time
		if !at.After(newest) {
			at = newest.Add(time.Second)
		}
	}
	end := ".yaml"
	if !complete {
		end = incomplete
	}
	for {
		name := at.Format(stampForm) + end
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			return name // a folder that can't be looked into says so at the write
		}
		at = at.Add(time.Second)
	}
}

// put writes a file so that it is there whole or not at all, with now as its time. A write that fails takes no room.
func put(dir, name string, text []byte, now time.Time) error {
	temp := filepath.Join(dir, writing)
	if err := os.Remove(temp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(text)
	err = cmp.Or(err, os.Chtimes(temp, now, now))
	err = cmp.Or(err, f.Sync())
	err = cmp.Or(err, f.Close())
	if err == nil {
		err = os.Rename(temp, filepath.Join(dir, name))
	}
	if err != nil {
		_ = os.Remove(temp)
		return err
	}
	folder, err := os.Open(dir)
	if err != nil {
		return err
	}
	return cmp.Or(folder.Sync(), folder.Close())
}

// cause says in words of its own why a call of the pod failed, when that is known.
func cause(err error) string {
	switch {
	case kube.Forbidden(err):
		return "the account of the pod has no right to it: upgrade the chart"
	case kube.TimedOut(err):
		return "the API server didn't answer in time"
	}
	return ""
}

// reason is what may be said of an error of a file. Any other text can quote what was read, so it isn't passed on.
func reason(err error) string {
	var path *fs.PathError
	var link *os.LinkError
	switch {
	case errors.As(err, &path):
		return path.Err.Error()
	case errors.As(err, &link):
		return link.Err.Error()
	}
	return "ploceus backup says why"
}

type note struct{ checked, last, problem string }

type copier struct {
	k          kube.Cluster
	build, dir string
	log        io.Writer
	note       note // as it stands
	written    note // as the ConfigMap has it
	writtenAt  time.Time
}

func newCopier(k kube.Cluster, build, dir string, log io.Writer) *copier {
	// The account may create nothing, which asking the cluster for its time takes.
	k.OwnClock, k.Limit = true, kube.RunLimit
	return &copier{k: k, build: build, dir: dir, log: log}
}

// KeepCopies makes a copy in dir whenever what a backup says has changed. It doesn't return.
func KeepCopies(k kube.Cluster, build, dir string, log io.Writer) {
	c := newCopier(k, build, dir, log)
	for {
		c.round(time.Now())
		time.Sleep(copyEvery)
	}
}

func (c *copier) round(now time.Time) {
	problem := kube.OneLine(c.copy(now), 300)
	if problem != "" && problem != c.note.problem {
		fmt.Fprintln(c.log, problem)
	}
	c.note.problem = problem
	c.tell(now)
}

// copy writes a copy when the newest one says something else, and gives what is wrong.
func (c *copier) copy(now time.Time) (problem string) {
	there, err := Copies(c.dir)
	if err != nil {
		return "the folder of the copies can't be read: " + reason(err)
	}
	c.note.last = ""
	if len(there) > 0 {
		c.note.last = there[0].Name
	}
	text, missing, err := Make(c.k, c.build)
	if err != nil {
		return "no copy can be made: " + cmp.Or(cause(err), "ploceus backup says why, unless only the pod of the copies is affected")
	}
	same := false
	if len(there) > 0 {
		newest, err := os.ReadFile(filepath.Join(c.dir, there[0].Name))
		same = err == nil && bare(newest) == bare(text)
	}
	if !same {
		name := nextName(c.dir, now, there, len(missing) == 0)
		if err := put(c.dir, name, text, now); err != nil {
			return "a copy can't be written, those before stay: " + reason(err)
		}
		c.note.last = name
		if err := c.prune(); err != nil {
			problem = "copies that are too many can't be removed: " + reason(err)
		}
	}
	c.note.checked = now.UTC().Format(time.RFC3339)
	if len(missing) > 0 {
		problem = fmt.Sprintf("the last copy is not complete, %d left out: ploceus backup names them", len(missing))
	}
	return problem
}

// prune runs only after a new copy is there.
func (c *copier) prune() error {
	there, err := Copies(c.dir)
	if err != nil {
		return err
	}
	for _, name := range surplus(there) {
		if err := os.Remove(filepath.Join(c.dir, name)); err != nil {
			return err
		}
	}
	return nil
}

// tell writes the note when the last copy or the problem changed, and else at most every noteEvery. A write that fails
// is tried again the next round.
func (c *copier) tell(now time.Time) {
	since := now.Sub(c.writtenAt).Abs()
	if !c.writtenAt.IsZero() && c.note.last == c.written.last && c.note.problem == c.written.problem &&
		(c.note.checked == c.written.checked || since < noteEvery) {
		return
	}
	data := map[string]string{"last": c.note.last, "problem": c.note.problem}
	if c.note.checked != "" { // left out, what an earlier pod wrote stays
		data["checked"] = c.note.checked
	}
	raw, err := json.Marshal(map[string]any{"data": data})
	if err == nil {
		_, err = c.k.In(CopiesNamespace).Run(nil, "patch", "configmap", CopiesNote, "--type=merge", "-p", string(raw))
	}
	if err != nil {
		why := cause(err)
		if strings.Contains(err.Error(), "(NotFound)") {
			why = "it isn't there: an upgrade of the chart makes it again"
		}
		fmt.Fprintln(c.log, "configmap "+CopiesNote+" can't be written: "+
			cmp.Or(why, "kubectl -n "+CopiesNamespace+" get configmap "+CopiesNote+" shows whether it is there"))
		return
	}
	c.written, c.writtenAt = c.note, now
}
