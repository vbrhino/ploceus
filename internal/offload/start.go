package offload

// The start of a run, with the key of the person who asks: a Job is made, suspended, and waited for until its pod
// takes the source. What can't get there is taken away again.

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/runs"
)

// The times of a start. Variables, so that a test can lower them.
var (
	startLook     = 2 * time.Second  // between two looks at the Job and its pod
	unplacedLimit = 15 * time.Minute // released, without a pod or with one that no node takes
	pullLimit     = 2 * time.Minute  // for an image that can't be pulled
	unreadLimit   = 5 * time.Minute  // of reads that fail in a row
	discardLimit  = 15 * time.Second // to take the Job away again
)

const (
	defaultTimeout = time.Hour
	defaultMemory  = "4Gi"
	defaultCPU     = "2"
	longestCommand = 100 << 10 // it stands in the Job, which has a limit
	runsPerRepo    = 1
	runsPerEnv     = 3
	volumeVersion  = 3 // of runsVersion, from which a run keeps its chunks and caches on a volume
	// runsVersion is what the chart writes for a cluster whose Ploceus can bring reports back and keep a volume.
	runsVersion = "3"
)

var errTooOld = errors.New("this cluster can't run builds and tests yet: upgrade Ploceus there")

var errReportsTooOld = tooOldForReports{}

type tooOldForReports struct{}

func (tooOldForReports) Error() string {
	return "this cluster can't bring reports back yet: upgrade Ploceus there"
}

func (tooOldForReports) Unwrap() error { return errTooOld }

// Settings are what a run is started with.
type Settings struct {
	Repo    string
	Command []string
	Reports []string
	Cache   []string // folders of the run that stay for the next one
	Fresh   bool     // an empty volume for the repository, in place of the one it has
	// CacheSize is the size of a volume that is made, 10Gi when empty; another size of one that is there is said.
	CacheSize string
	Dir       string // the folder of the source the command runs in
	Image     string
	Memory    string // 4Gi when empty
	CPU       string // 2 when empty
	Timeout   time.Duration
	Who       string
	Agent     bool // a coding agent started it
}

// Started is a run whose pod takes the source.
type Started struct{ Job, UID, ID, Pod string }

func (s Settings) checked() (Settings, error) {
	if s.Timeout == 0 {
		s.Timeout = defaultTimeout
	}
	if s.Memory == "" {
		s.Memory = defaultMemory
	}
	if s.CPU == "" {
		s.CPU = defaultCPU
	}
	size := 0
	for _, arg := range s.Command {
		size += len(arg) + 1
	}
	switch {
	case s.Repo == "":
		return s, errors.New("a run belongs to a repository: none is named")
	case s.Image == "":
		return s, errors.New("name the image that the command runs in")
	case len(s.Command) == 0 || s.Command[0] == "":
		return s, errors.New("there is no command to run")
	case size > longestCommand:
		return s, fmt.Errorf("the command is longer than %d KiB: put it in a script of the repository", longestCommand>>10)
	}
	if err := runs.Reports(s.Reports); err != nil {
		return s, err
	}
	if err := runs.Cache(s.Cache); err != nil {
		return s, err
	}
	if err := runs.CacheSize(s.CacheSize); err != nil {
		return s, fmt.Errorf("the size of the volume: %w", err)
	}
	if err := runs.Limits(s.Memory, s.CPU, s.Timeout); err != nil {
		return s, err
	}
	return s, nil
}

// errorLimit is the longest error of the cluster that is passed on, in bytes.
const errorLimit = 600

// Left is an error of a start whose Job may still be in the environment.
type Left struct{ error }

// Unwrap gives the error that ended the start.
func (l Left) Unwrap() error { return l.error }

// clean is an error of the cluster as one line without control characters: it can hold anything.
type clean struct{ error }

func (c clean) Error() string { return kube.OneLine(c.error.Error(), errorLimit) }

func (c clean) Unwrap() error { return c.error }

// Start makes the Job of a run in the environment of k, a key of kube.Developer, and comes back when its pod takes the
// source. say gets what a person wants to know meanwhile. When it gives an error, or ctx ends, the Job is gone.
func Start(ctx context.Context, k kube.Cluster, s Settings, say func(string)) (_ Started, err error) {
	// A call that ctx ended says so, however kubectl ended.
	defer func() {
		if err != nil && ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
			err = fmt.Errorf("%w: %w", ctx.Err(), err)
		}
	}()
	s, err = s.checked()
	if err != nil {
		return Started{}, err
	}
	// Steady: the Ctrl-C that ends ctx must not end the kubectl that takes the Job away.
	k.Steady, k.Context, k.Limit = true, ctx, kube.RunLimit
	last := ""
	once := func(line string) {
		if line != last && say != nil {
			say(line)
		}
		last = line
	}
	image, version, err := imageOfRuns(k, len(s.Reports) > 0)
	if err != nil {
		return Started{}, err
	}
	if closed, _ := k.Closed(); closed { // no answer is no: the API server refuses what is made there
		return Started{}, errors.New(kube.ClosedWhy(k.NS))
	}
	if err := k.Touch(); kube.RefusedAsClosed(err) {
		return Started{}, errors.New(kube.ClosedWhy(k.NS))
	} else if err != nil {
		return Started{}, clean{err}
	}
	if version < volumeVersion {
		once("this cluster keeps nothing between two runs yet, no caches either: upgrade Ploceus there")
	}
	run, held, volume, err := makeRun(ctx, k, s, image, version >= volumeVersion)
	if err != nil {
		return Started{}, dropFresh(k, volume, err)
	}
	if err := countAgain(k, s.Repo, run); err != nil {
		return Started{}, dropFresh(k, volume, discard(k, run, err))
	}
	if err := releaseHeld(k, held, once); err != nil {
		return Started{}, dropFresh(k, volume, discard(k, run, err))
	}
	logged := dropClaims(k, shortRepo(s.Repo), volume.others, volume.going, once)
	switch {
	case volume.replaced != "":
		line := "starts with an empty volume; the one before, " + volume.replaced + ", goes"
		if logged {
			line += ", with the logs of the earlier runs"
		}
		once(line)
	case s.CacheSize != "" && volume.size != "" && kube.Quantity(volume.size) != kube.Quantity(s.CacheSize):
		once("the volume of this repository is " + volume.size + "; --fresh makes a new one of " + s.CacheSize)
	}
	run.Pod, err = await(ctx, k, run, shortRepo(s.Repo), once)
	if err != nil {
		return Started{}, discard(k, run, err)
	}
	return run, nil
}

// imageOfRuns is the image of Ploceus, of a cluster that can run these and, with reports, bring them back, and what that
// cluster can do.
func imageOfRuns(k kube.Cluster, reports bool) (string, int, error) {
	var cm struct{ Data map[string]string }
	err := k.In(kube.SharedNS).Get(&cm, "configmap", kube.RelayState)
	switch {
	case err != nil && !strings.Contains(err.Error(), "(NotFound)"):
		return "", 0, fmt.Errorf("the image of Ploceus: %w", clean{err})
	case cm.Data["image"] == "":
		return "", 0, errTooOld
	}
	version, err := strconv.Atoi(cm.Data["runs"])
	if err != nil {
		version = 0
	}
	if reports {
		if version < 2 {
			return "", 0, errReportsTooOld
		}
	} else if version < 1 {
		return "", 0, errTooOld
	}
	return cm.Data["image"], version, nil
}

// makeRun makes the Job when the environment has room for it, and returns the ended runs of the repository that room
// found to release later. With keep, the Job has the volume of the repository, which is chosen only when there is room,
// returned with the other usable claims of the repository, and with an error too once it is chosen. Two that start at
// once take the same name, so one of them is refused and reads again.
func makeRun(ctx context.Context, k kube.Cluster, s Settings, image string, keep bool) (Started, []runs.Run, claimed, error) {
	short := shortRepo(s.Repo)
	var failed error
	var volume claimed
	for range 5 {
		n, held, err := room(k, s.Repo, short)
		if err != nil {
			return Started{}, nil, volume, err
		}
		if keep && volume.name == "" {
			if volume, err = claimOf(k, short, s.Fresh, s.CacheSize); err != nil {
				return Started{}, nil, volume, err
			}
		}
		nonce := make([]byte, 8)
		if _, err := rand.Read(nonce); err != nil {
			return Started{}, nil, volume, err
		}
		start := hex.EncodeToString(nonce)
		name := jobName(short, n)
		raw, err := json.Marshal(jobOf(s, name, short, image, volume.name, start))
		if err != nil {
			return Started{}, nil, volume, err
		}
		if err := ctx.Err(); err != nil {
			return Started{}, nil, volume, err
		}
		var made struct{ Metadata struct{ UID string } }
		// Not ended with ctx: a Job can have been made while its answer never came.
		create := k
		create.Context = context.WithoutCancel(ctx)
		out, err := create.Run(raw, "create", "-f", "-", "-o", "json")
		if err == nil {
			err = json.Unmarshal([]byte(out), &made)
		}
		if err == nil && made.Metadata.UID != "" {
			return Started{Job: name, UID: made.Metadata.UID, ID: runs.ID(made.Metadata.UID)}, held, volume, nil
		}
		if err == nil {
			err = errors.New("the answer names no Job")
		}
		taken := strings.Contains(err.Error(), "(AlreadyExists)")
		failed = fmt.Errorf("the run couldn't be made: %w", clean{err})
		if err := discardOwn(create, name, start, failed); err != nil {
			return Started{}, nil, volume, err
		}
		if !taken {
			return Started{}, nil, volume, failed
		}
	}
	return Started{}, nil, volume, failed
}

// releaseHeld stops the ended runs that room found, after the new Job has passed the second count, so that a start
// that gives way leaves their logs.
func releaseHeld(k kube.Cluster, held []runs.Run, say func(string)) error {
	for _, r := range held {
		say("stops run " + r.ID + ", whose command has ended; its log goes with it")
		if _, err := runs.Release(k, r.ID); err != nil && !errors.Is(err, runs.ErrNone) {
			return fmt.Errorf("run %s couldn't be stopped: %w", r.ID, clean{err})
		}
	}
	return nil
}

// discardOwn takes away the Job that a failed call made after all, told by start. The error is nil when there is none.
func discardOwn(k kube.Cluster, name, start string, failed error) error {
	k.Context = context.Background()
	k.Limit = discardLimit
	var job struct {
		Metadata struct {
			UID         string
			Annotations map[string]string
		}
	}
	err := k.Get(&job, "job", name)
	switch {
	case err != nil && strings.Contains(err.Error(), "(NotFound)"):
		return nil
	case err != nil:
		return Left{fmt.Errorf("%w; whether Job %s was made can't be read (%s), so it may go on", failed, name, clean{err}.Error())}
	case job.Metadata.Annotations[kube.RunStartKey] != start:
		return nil
	}
	return discard(k, Started{Job: name, UID: job.Metadata.UID, ID: runs.ID(job.Metadata.UID)}, failed)
}

// discard takes the Job of a run away, with a time of its own as that of the start may be over, and gives why.
func discard(k kube.Cluster, run Started, why error) error {
	ctx, done := context.WithTimeout(context.Background(), discardLimit)
	defer done()
	k.Context, k.Limit = ctx, discardLimit
	err := runs.Discard(k, run.Job, run.UID)
	// A conflict is one of the UID: the Job of the name is another one now.
	if err == nil || strings.Contains(err.Error(), "(NotFound)") || strings.Contains(err.Error(), "(Conflict)") {
		return why
	}
	return Left{fmt.Errorf("%w; run %s couldn't be taken away (%s) and may go on", why, run.ID, clean{err}.Error())}
}

// countAgain counts the unfinished runs after this one's Job is made, without this run by UID. Two starts that both
// saw room before their Job can find too many together; each that does gives way.
func countAgain(k kube.Cluster, repo string, run Started) error {
	jobs, pods, err := readRuns(k)
	if err != nil {
		return fmt.Errorf("the runs couldn't be counted again: %w", clean{err})
	}
	jobs = slices.DeleteFunc(jobs, func(j runs.Job) bool { return j.Metadata.UID == run.UID })
	unfinished, _ := runs.Open(jobs, pods, time.Now())
	return refusal(k.NS, repo, unfinished)
}

// refusal says why the repository or the environment has no room for a run, from the runs that haven't ended.
func refusal(ns, repo string, unfinished []runs.Run) error {
	var mine, all []string
	for _, r := range unfinished {
		all = append(all, r.ID)
		if r.Repo == repo {
			mine = append(mine, r.ID+", started by "+cmp.Or(runs.Starter(r, 200), "somebody"))
		}
	}
	switch {
	case len(mine) >= runsPerRepo:
		return fmt.Errorf("%s has a run already: %s; a repository has one at a time. Start again when it has ended", repo, strings.Join(mine, " and "))
	case len(all) >= runsPerEnv:
		return fmt.Errorf("%s has %d runs already: %s; an environment has %d at a time. Start again when one has ended", ns, len(all), strings.Join(all, ", "), runsPerEnv)
	}
	return nil
}

// readRuns reads the Jobs and pods of the environment. The Jobs first: a pod that is made between the two reads is
// then seen.
func readRuns(k kube.Cluster) ([]runs.Job, []kube.Pod, error) {
	var jobs struct{ Items []runs.Job }
	if err := k.Get(&jobs, "jobs", "-l", kube.RunLabel); err != nil {
		return nil, nil, err
	}
	var pods struct{ Items []kube.Pod }
	if err := k.Get(&pods, "pods"); err != nil {
		return nil, nil, err
	}
	return jobs.Items, pods.Items, nil
}

// room gives the number of the next Job of the repository, and the runs of it to stop: their command ended and
// their pod only holds the log. It refuses when the repository or the environment has no room for one more.
func room(k kube.Cluster, repo, short string) (int, []runs.Run, error) {
	jobs, pods, err := readRuns(k)
	if err != nil {
		return 0, nil, clean{err}
	}
	unfinished, held := runs.Open(jobs, pods, time.Now())
	if err := refusal(k.NS, repo, unfinished); err != nil {
		return 0, nil, err
	}
	n := 0
	for _, j := range jobs {
		if number, ok := strings.CutPrefix(j.Metadata.Name, "exec-"+short+"-"); ok {
			if i, err := strconv.Atoi(number); err == nil {
				n = max(n, i)
			}
		}
	}
	return n + 1, slices.DeleteFunc(held, func(r runs.Run) bool { return r.Repo != repo }), nil
}
