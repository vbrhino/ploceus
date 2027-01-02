package visit

// The door answers anybody who reaches the address of a service that sleeps. It reads which hosts sleep, writes down
// that somebody asked, and never wakes anything itself.

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

const (
	statePath = "/.ploceus/door"
	visitHead = "X-Ploceus-Visit"
	doorHead  = "X-Ploceus-Door"
	doorNS    = "ploceus-system"

	readEvery   = 2 * time.Second
	askEvery    = 10 * time.Second
	answerLimit = 9 * time.Second // the whole ask, below the 10 s that the server writes
	retryAfter  = "5"

	mostAsks = 4
	askWait  = 5 * time.Second

	sleeping = "This service is asleep. Opening it in a browser wakes it.\n"
	noHost   = "no service here"
)

//go:embed door.html
var pageHTML string

var (
	pageStyle  = between(pageHTML, "<style>", "</style>")
	pageScript = between(pageHTML, "<script>", "</script>")
	// The page gets nothing from anywhere, and only its own script and style.
	policy = "default-src 'none'; script-src " + hash(pageScript) + "; style-src " + hash(pageStyle) +
		"; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'"
)

func between(text, open, close string) string {
	_, after, found := strings.Cut(text, open)
	if !found {
		panic("door.html has no " + open)
	}
	body, _, found := strings.Cut(after, close)
	if !found {
		panic("door.html has no " + close)
	}
	return body
}

func hash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

// Door is the page of a service that sleeps. kubeHosts and kubeAsk are what it does to the cluster; the rest is its own.
type Door struct {
	readHosts func(context.Context) (map[string]Host, error)
	writeAsk  func(context.Context, string, string) error
	now       func() time.Time
	answer    time.Duration
	log       func(environment string, written bool)
	warn      func(error)

	mu      sync.Mutex
	hosts   map[string]Host
	known   bool
	lastTry time.Time
	reading bool
	done    chan struct{}
	asks    map[string]time.Time
	failed  map[string]bool
	slots   chan struct{}
}

func newDoor() *Door {
	return &Door{
		now:    time.Now,
		answer: answerLimit,
		log: func(environment string, written bool) {
			fmt.Fprintf(os.Stdout, "door: ask %q written=%t\n", environment, written)
		},
		warn:   func(err error) { fmt.Fprintf(os.Stderr, "door: %v\n", err) },
		asks:   map[string]time.Time{},
		failed: map[string]bool{},
		slots:  make(chan struct{}, mostAsks),
	}
}

// Run reads and writes the ConfigMaps of ploceus-system, and serves the door at :8080.
func Run() error {
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	k.Limit = kube.DoorLimit
	d := newDoor()
	d.readHosts = func(ctx context.Context) (map[string]Host, error) { return kubeHosts(ctx, k) }
	d.writeAsk = func(ctx context.Context, environment, at string) error { return kubeAsk(ctx, k, environment, at) }
	return d.serve(":8080")
}

func kubeHosts(ctx context.Context, k kube.Cluster) (map[string]Host, error) {
	k.Context = ctx
	var cm struct{ Data map[string]string }
	if err := k.In(doorNS).Get(&cm, "configmap", HostsMap); err != nil {
		return nil, err
	}
	raw, ok := cm.Data[HostsKey]
	if !ok {
		return nil, fmt.Errorf("ConfigMap %s has no %s", HostsMap, HostsKey)
	}
	var read map[string]Host
	if err := json.Unmarshal([]byte(raw), &read); err != nil {
		return nil, err
	}
	all := make(map[string]Host, len(read))
	for host, h := range read {
		all[normalize(host)] = h
	}
	return all, nil
}

func kubeAsk(ctx context.Context, k kube.Cluster, environment, at string) error {
	k.Context = ctx
	patch, err := json.Marshal(map[string]any{"data": map[string]string{environment: at}})
	if err != nil {
		return err
	}
	_, err = k.In(doorNS).Run(nil, "patch", "configmap", AsksMap, "--type=merge", "-p", string(patch))
	return err
}

// hostsNow gives what was read, reading again when that is older than two seconds. A read that fails keeps the last good
// answer; only one read runs at a time. Until a read has succeeded, the others wait for the one in progress, because a
// plain text they got now would never reload. Once there is an answer, a later read leaves it to them at once. The read
// belongs to everybody who waits for it, so wait ends with the visitor while read only ends at its own deadline.
func (d *Door) hostsNow(wait, read context.Context) (map[string]Host, bool) {
	d.mu.Lock()
	if !d.lastTry.IsZero() && d.now().Sub(d.lastTry) < readEvery {
		all, ok := d.hosts, d.known
		d.mu.Unlock()
		return all, ok
	}
	if d.reading {
		if d.known {
			all, ok := d.hosts, d.known
			d.mu.Unlock()
			return all, ok
		}
		done := d.done
		d.mu.Unlock()
		select {
		case <-done:
		case <-wait.Done():
			return nil, false
		case <-read.Done():
			return nil, false
		}
		d.mu.Lock()
		all, ok := d.hosts, d.known
		d.mu.Unlock()
		return all, ok
	}
	d.reading, d.done = true, make(chan struct{})
	d.mu.Unlock()

	got, err := d.readHosts(read)
	if err != nil {
		d.warn(err)
	}

	d.mu.Lock()
	d.reading = false
	d.lastTry = d.now()
	if err == nil {
		d.hosts, d.known = got, true
	}
	all, ok, done := d.hosts, d.known, d.done
	d.mu.Unlock()
	close(done)
	return all, ok
}

type claim int

const (
	writeNow claim = iota
	writeHeld
	writeFailed
)

// claim records that this environment is asked about now, and says whether it may be written: at most once in ten
// seconds, whoever asks. A write that failed is remembered, so that its next asks are told the truth and not that all
// is well.
func (d *Door) claim(environment string, now time.Time) claim {
	d.mu.Lock()
	defer d.mu.Unlock()
	if last, asked := d.asks[environment]; asked && now.Sub(last) < askEvery {
		if d.failed[environment] {
			return writeFailed
		}
		return writeHeld
	}
	d.asks[environment] = now
	d.failed[environment] = false
	return writeNow
}

func (d *Door) wrote(environment string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failed[environment] = err != nil
}

// unclaim gives the ten seconds of an ask back when there was no place to write it in time.
func (d *Door) unclaim(environment string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.asks, environment)
	delete(d.failed, environment)
}

// take waits for one of the four places to write an ask, and says whether it came within five seconds and before the
// deadline of this answer. Waiting is the visitor's: it ends when the visitor leaves or the answer is due.
func (d *Door) take(wait, limit context.Context) bool {
	select {
	case d.slots <- struct{}{}:
		return true
	default:
	}
	timer := time.NewTimer(askWait)
	defer timer.Stop()
	select {
	case d.slots <- struct{}{}:
		return true
	case <-timer.C:
		return false
	case <-wait.Done():
		return false
	case <-limit.Done():
		return false
	}
}

func (d *Door) free() { <-d.slots }

func (d *Door) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" && (r.Method == http.MethodGet || r.Method == http.MethodHead) && net.ParseIP(hostOf(r)) != nil {
		d.health(w, r)
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == statePath {
		if !visitor(r) {
			d.base(w)
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		d.ask(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		d.unavailable(w, r)
		return
	}
	read, stop := context.WithTimeout(context.WithoutCancel(r.Context()), d.answer)
	defer stop()
	all, ok := d.hostsNow(r.Context(), read)
	if !ok {
		d.unavailable(w, r)
		return
	}
	host, ok := all[hostOf(r)]
	if !ok {
		d.base(w)
		http.Error(w, noHost, http.StatusNotFound)
		return
	}
	if r.URL.Path == statePath && r.Method == http.MethodGet {
		d.state(w, host.State)
		return
	}
	d.page(w, r, host.State)
}

// visitor says whether this is the page of the door, and not another site: a page elsewhere can't send X-Ploceus-Visit
// without a preflight, and the door answers no preflight. Over http a browser sends no Sec-Fetch-Site.
func visitor(r *http.Request) bool {
	if r.Header.Get(visitHead) != "1" {
		return false
	}
	site := r.Header.Values("Sec-Fetch-Site")
	return len(site) == 0 || len(site) == 1 && site[0] == "same-origin"
}

func (d *Door) ask(w http.ResponseWriter, r *http.Request) {
	ctx, end := context.WithTimeout(context.WithoutCancel(r.Context()), d.answer)
	defer end()
	// A visitor who leaves after asking still gets its ask written once it has a place: the read and the write go on
	// without its request. The wait for a place still ends when the visitor leaves.
	all, ok := d.hostsNow(ctx, ctx)
	if !ok {
		d.unavailable(w, r)
		return
	}
	host, ok := all[hostOf(r)]
	if !ok {
		d.base(w)
		http.Error(w, noHost, http.StatusNotFound)
		return
	}
	d.base(w)
	now := d.now()
	if host.State != Asleep {
		d.log(host.Environment, false)
		w.WriteHeader(http.StatusAccepted)
		return
	}
	switch d.claim(host.Environment, now) {
	case writeFailed:
		d.log(host.Environment, false)
		d.notWritten(w)
		return
	case writeHeld:
		d.log(host.Environment, false)
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if !d.take(r.Context(), ctx) {
		d.unclaim(host.Environment)
		d.log(host.Environment, false)
		d.notWritten(w)
		return
	}
	defer d.free()
	if err := d.writeAsk(ctx, host.Environment, now.UTC().Format(time.RFC3339)); err != nil {
		d.wrote(host.Environment, err)
		d.warn(err)
		d.log(host.Environment, false)
		d.notWritten(w)
		return
	}
	d.wrote(host.Environment, nil)
	d.log(host.Environment, true)
	w.WriteHeader(http.StatusAccepted)
}

func (d *Door) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, "ok\n")
	}
}

func (d *Door) base(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Robots-Tag", "noindex")
	h.Set(doorHead, "1")
}

func (d *Door) unavailable(w http.ResponseWriter, r *http.Request) {
	d.base(w)
	w.Header().Set("Retry-After", retryAfter)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, sleeping)
	}
}

// notWritten is the answer to an ask that the cluster didn't take. Without a place the claim is given back, so the next
// ask may write at once; a write that failed keeps its ten seconds. Either way the page is told to come back after five,
// which is the same answer as for a service that sleeps.
func (d *Door) notWritten(w http.ResponseWriter) {
	d.base(w)
	w.Header().Set("Retry-After", retryAfter)
	http.Error(w, "the ask could not be written", http.StatusServiceUnavailable)
}

func (d *Door) page(w http.ResponseWriter, r *http.Request, state string) {
	d.base(w)
	w.Header().Set("Retry-After", retryAfter)
	if !strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, sleeping)
		}
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", policy)
	w.WriteHeader(http.StatusServiceUnavailable)
	if r.Method != http.MethodHead {
		_, _ = w.Write(pageFor(state))
	}
}

func (d *Door) state(w http.ResponseWriter, state string) {
	d.base(w)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	raw, err := json.Marshal(struct {
		State string `json:"state"`
	}{state})
	if err == nil {
		_, _ = w.Write(raw)
	}
}

func (d *Door) serve(addr string) error {
	server := d.server(addr)
	ctx, end := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer end()
	failed := make(chan error, 1)
	go func() { failed <- server.ListenAndServe() }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	last, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return server.Shutdown(last)
}

func (d *Door) server(addr string) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           d,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}

// hostOf is the host of a request: lower case, without a port and without the last dot.
func hostOf(r *http.Request) string {
	host := r.Host
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return normalize(host)
}

func normalize(host string) string {
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

func pageFor(state string) []byte {
	return []byte(strings.Replace(pageHTML, "{{state}}", line(state), 1))
}

func line(state string) string {
	switch state {
	case Asleep:
		return "Waking it up."
	case Queued:
		return "In the queue: it starts once there is room and what it needs runs."
	case Starting:
		return "Starting."
	case Slow:
		return "It takes longer than usual. Whoever deployed it sees why in Ploceus."
	}
	return ""
}
