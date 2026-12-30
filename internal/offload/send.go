package offload

// The way of a working copy to the pod of a run: what goes along is described here, and "io" is asked over kubectl exec
// for what it lacks until it has all of it. A line that breaks is taken up again where it was.

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/checkout"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/wake"
)

// The times of a send. Variables, so that a test can lower them.
var (
	sendBase   = 30 * time.Second // of one question, before what its bytes need
	sendRate   = int64(20 << 10)  // the slowest line that is waited for, in bytes a second
	sendWaits  = []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second}
	sendGiveUp = 9 * time.Minute // without a new chunk; less than "io" waits
	sayEvery   = 10 * time.Second
)

// describe is Describe. A variable, so that a test can have a file change meanwhile.
var describe = Describe

const (
	ioProgram   = "ploceus" // the entrypoint of the image of "io"
	answerLimit = 4 << 20   // of what a question gives: every hash of the largest manifest is less
	saidLimit   = 4 << 10
)

// Source is a working copy as it goes to a run.
type Source struct {
	Root     *os.Root
	Manifest Manifest
	Left     []checkout.Left // what stays behind, each path as one line

	dir     string
	include []string
}

// Read lists and describes the working copy that dir is in. include is that of checkout.Files.
func Read(dir string, include []string) (*Source, error) {
	s := &Source{dir: dir, include: include}
	if err := s.read(); err != nil {
		return nil, err
	}
	return s, nil
}

// Close ends the use of the folder.
func (s *Source) Close() error { return s.Root.Close() }

// read takes the folder as it is now. A file can change while it is described, which once more mostly gets past.
func (s *Source) read() error {
	err := s.list()
	if errors.Is(err, ErrChanged) {
		err = s.list()
	}
	return err
}

func (s *Source) list() error {
	// The errors are made one line: that of the system names a file as it is.
	l, err := checkout.Files(s.dir, s.include)
	if err != nil {
		return clean{err}
	}
	root, err := os.OpenRoot(l.Root)
	if err != nil {
		return clean{err}
	}
	m, err := describe(root, l.Paths)
	if err != nil {
		_ = root.Close()
		if errors.Is(err, fs.ErrNotExist) { // it was listed a moment ago
			err = fmt.Errorf("%w: %w", err, ErrChanged)
		}
		return clean{err}
	}
	if s.Root != nil {
		_ = s.Root.Close()
	}
	for i := range l.Left {
		l.Left[i].Path = kube.OneLine(l.Left[i].Path, whyLimit)
	}
	s.Root, s.Manifest, s.Left = root, m, l.Left
	return nil
}

// Launch starts a run and sends it the source. When it gives an error, or ctx ends, the Job is gone.
func Launch(ctx context.Context, k kube.Cluster, s Settings, src *Source, say func(string)) (Started, error) {
	run, err := Start(ctx, k, s, say)
	if err != nil {
		return Started{}, err
	}
	if err := Send(ctx, k, run, src, say); err != nil {
		return Started{}, err
	}
	return run, nil
}

// Send brings the source to the pod of a run and starts it. say gets what a person wants to know meanwhile. When it
// gives an error, or ctx ends, the Job is gone.
func Send(ctx context.Context, k kube.Cluster, run Started, src *Source, say func(string)) (err error) {
	defer func() {
		if err != nil && ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
			err = fmt.Errorf("%w: %w", ctx.Err(), err)
		}
	}()
	if say == nil {
		say = func(string) {}
	}
	// Steady: the Ctrl-C that ends ctx must not end the kubectl that takes the Job away.
	k.Steady, k.Context, k.Limit = true, ctx, kube.RunLimit
	s := &sending{talk: talk{ctx: ctx, k: k, run: run}, src: src, say: say, last: time.Now()}
	if err := s.send(); err != nil {
		return discard(k, run, fmt.Errorf("run %s didn't get its source: %w", run.ID, err))
	}
	return nil
}

// talk is the conversation with one run's pod over kubectl exec.
type talk struct {
	ctx context.Context
	k   kube.Cluster
	run Started
}

// sending is one send of a source.
type sending struct {
	talk
	src *Source
	say func(string)

	pending []string  // what the pod lacks, as far as is known
	last    time.Time // when the last new chunk arrived
	tries   int       // breaks since then
	changed bool      // a file changed once
	began   bool      // what is sent has been said
	told    time.Time
}

// broken is an end of kubectl that says nothing of the run: the question is asked again.
type broken string

func (b broken) Error() string { return string(b) }

func (s *sending) send() error {
	for {
		err := s.once()
		var file *fileError
		var line broken
		switch {
		case err == nil:
			return nil
		case s.ctx.Err() != nil:
			return s.ctx.Err()
		case errors.As(err, &file) && errors.Is(err, ErrChanged):
			if err := s.again(file.path); err != nil {
				return err
			}
			continue
		case !errors.As(err, &line):
			return err
		}
		// At once, so that a pod that is over isn't waited for.
		if err := s.alive(); err != nil && !errors.As(err, new(broken)) {
			return err
		}
		if time.Since(s.last) >= sendGiveUp {
			return fmt.Errorf("no new chunk for %s: %w", sendGiveUp, line)
		}
		if s.tries == 1 {
			s.say("the line is down, tries again")
		}
		wait := sendWaits[min(s.tries, len(sendWaits)-1)]
		s.tries++
		select {
		case <-s.ctx.Done():
			return s.ctx.Err()
		case <-time.After(wait):
		}
	}
}

// again takes the folder anew after the file at p changed, the first time only.
func (s *sending) again(p string) error {
	why := fmt.Errorf("%q: changed while it was sent", p)
	if s.changed {
		return why
	}
	s.changed, s.pending = true, nil // another manifest: what it doesn't lack didn't arrive for that
	err := s.src.read()
	if errors.Is(err, ErrChanged) {
		return why
	}
	return err
}

// once asks what is missing, sends it and starts the run.
func (s *sending) once() error {
	if err := s.alive(); err != nil {
		return err
	}
	sizes := map[string]int{}
	for _, e := range s.src.Manifest.Entries {
		for i, h := range e.Chunks {
			sizes[h] = chunkLen(e.Size, i)
		}
	}
	if err := s.ask(sizes); err != nil {
		return err
	}
	for len(s.pending) > 0 {
		if err := s.batch(); err != nil {
			return err
		}
		if len(s.pending) > 0 && time.Since(s.told) >= sayEvery {
			s.told = time.Now()
			s.say(sizeText(total(sizes, s.pending)) + " left")
		}
	}
	_, err := s.call("start", nil)
	return err
}

// ask gets what the pod lacks. What it lacked before and doesn't now has arrived, however its call ended.
func (s *sending) ask(sizes map[string]int) error {
	manifest, err := json.Marshal(s.src.Manifest)
	if err != nil {
		return err
	}
	said, err := s.call("missing", manifest)
	if err != nil {
		return err
	}
	missing := strings.Fields(said)
	lacks := map[string]bool{}
	for _, h := range missing {
		if _, ok := sizes[h]; !ok {
			return errors.New("the pod asks for a chunk that the folder hasn't got")
		}
		lacks[h] = true
	}
	if slices.ContainsFunc(s.pending, func(h string) bool { return !lacks[h] }) {
		s.arrived()
	}
	s.pending = missing
	if s.began {
		return nil
	}
	s.began, s.told = true, time.Now()
	var files int64
	for _, e := range s.src.Manifest.Entries {
		files += e.Size
	}
	var all int64
	for _, n := range sizes {
		all += int64(n)
	}
	count, noun := len(s.src.Manifest.Entries), "files"
	if count == 1 {
		noun = "file"
	}
	s.say(fmt.Sprintf("sends %s %s, %s; %s is there already", grouped(count), noun, sizeText(files), sizeText(all-total(sizes, missing))))
	return nil
}

func (s *sending) arrived() { s.last, s.tries = time.Now(), 0 }

// batch sends the next of what is lacking. It is whole before the first byte goes, so a file that changed never leaves
// half of it on the way.
func (s *sending) batch() error {
	var data bytes.Buffer
	z := gzip.NewWriter(&data)
	rest, err := Batch(z, s.src.Root, s.src.Manifest, s.pending)
	if err != nil {
		return err
	}
	if err := z.Close(); err != nil {
		return err
	}
	if _, err := s.call("receive", data.Bytes()); err != nil {
		return err
	}
	s.pending = rest
	s.arrived()
	return nil
}

// alive says why the pod takes no source any more. Another pod can have its name.
func (t *talk) alive() error {
	var pod waitedPod
	switch err := t.k.Get(&pod, "pod", t.run.Pod); {
	case err != nil && strings.Contains(err.Error(), "(NotFound)"):
		return errors.New("its pod is gone")
	case err != nil:
		return broken(quiet(err.Error()))
	case !slices.ContainsFunc(pod.Metadata.OwnerReferences, func(o struct{ UID string }) bool { return o.UID == t.run.UID }):
		return errors.New("the pod of its name is that of another Job now")
	case pod.Metadata.DeletionTimestamp != nil:
		return errors.New("its pod is being taken away: somebody stopped it")
	case pod.Status.Phase == "Succeeded" || pod.Status.Phase == "Failed":
		return errors.New("its pod is over")
	}
	// Only "io": the command can have ended already when the answer of the start got lost.
	for _, c := range pod.Status.ContainerStatuses {
		if c.Name == "io" && c.State.Terminated != nil {
			return errors.New("its pod is over")
		}
	}
	return nil
}

// command is one call of the program in "io", in the container "io".
func (t *talk) command(ctx context.Context, verb string, flags []string, stdin bool) *exec.Cmd {
	args := []string{"exec", t.run.Pod, "-c", "io", "--", ioProgram, "offload", verb}
	args = append(args, flags...)
	if stdin {
		args = slices.Insert(args, 1, "-i")
	}
	k := t.k
	// Not steady: that limits a request to less than a batch or a log can take.
	k.Steady, k.Context = false, ctx
	cmd := k.Command(args...)
	// A group of its own, so that Ctrl-C in a terminal reaches Ploceus and not kubectl.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

// call puts one question to "io" and gives its answer. The error is a broken when the pod didn't say no itself.
func (s *sending) call(verb string, stdin []byte) (string, error) {
	limit := sendBase + time.Duration(int64(len(stdin))*int64(time.Second)/sendRate)
	ctx, done := context.WithTimeout(s.ctx, limit)
	defer done()
	cmd := s.command(ctx, verb, nil, stdin != nil)
	cmd.Stdin = bytes.NewReader(stdin)
	out, errs := &capped{limit: answerLimit}, &capped{limit: saidLimit}
	cmd.Stdout, cmd.Stderr = out, errs
	err := cmd.Run()
	if s.ctx.Err() != nil {
		return "", s.ctx.Err()
	}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.ExitCode() == Refused:
		why, _, _ := strings.Cut(errs.String(), "command terminated with exit code")
		return "", fmt.Errorf("its pod refused: %s", quiet(why))
	case err != nil && ctx.Err() != nil:
		return "", broken(fmt.Sprintf("kubectl exec %s didn't end within %s", verb, limit.Round(time.Second)))
	case err != nil:
		return "", broken("kubectl exec " + verb + ": " + quiet(errs.String()+" "+err.Error()))
	}
	said, whole := strings.CutSuffix(out.String(), wholeLine+"\n")
	if !whole {
		return "", broken("kubectl exec " + verb + " ended without the whole answer")
	}
	return said, nil
}

// capped keeps the start of what is written and drops the rest.
type capped struct {
	bytes.Buffer
	limit int
}

func (c *capped) Write(p []byte) (int, error) {
	c.Buffer.Write(p[:min(len(p), max(c.limit-c.Len(), 0))])
	return len(p), nil
}

// ReadFrom is that of io.Writer alone: that of the buffer would go past the limit.
func (c *capped) ReadFrom(r io.Reader) (int64, error) {
	return io.Copy(struct{ io.Writer }{c}, r)
}

var userOfAddress = regexp.MustCompile(`://[^/\s"']*@`)

// quiet is a text of the cluster or of kubectl as one line, without the user and password of an address.
func quiet(s string) string { return kube.OneLine(userOfAddress.ReplaceAllString(s, "://"), whyLimit) }

// total is the size of these chunks.
func total(sizes map[string]int, hashes []string) (n int64) {
	for _, h := range hashes {
		n += int64(sizes[h])
	}
	return n
}

func sizeText(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%d MiB", n>>20)
	case n >= 1<<10:
		return fmt.Sprintf("%d KiB", n>>10)
	}
	return fmt.Sprintf("%d B", n)
}

// grouped is a count with a comma after every three digits.
func grouped(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// Asleep says whether workloads of the environment sleep, so that its services don't answer.
func Asleep(k kube.Cluster) (bool, error) {
	all, err := k.Workloads()
	if err != nil {
		return false, clean{err}
	}
	return slices.ContainsFunc(all, kube.Workload.Asleep), nil
}

// Wake asks the waker for the whole environment and waits for it. Only who asked for it gets this.
func Wake(ctx context.Context, k kube.Cluster, out io.Writer) error {
	k.Context = ctx
	err := wake.All(k, out)
	if err != nil && ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
		err = fmt.Errorf("%w: %w", ctx.Err(), err)
	}
	return err
}
