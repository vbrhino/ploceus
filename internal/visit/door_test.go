package visit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

var beginning = time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)

type clock struct{ at time.Time }

func (c *clock) now() time.Time { return c.at }

// withHosts is a door with a fixed clock and a read that answers what a test gives it.
func withHosts(hosts map[string]Host, c *clock) *Door {
	d := newDoor()
	d.now = c.now
	d.readHosts = func(context.Context) (map[string]Host, error) { return hosts, nil }
	d.writeAsk = func(context.Context, string, string) error { return nil }
	d.log = func(string, bool) {}
	d.warn = func(error) {}
	return d
}

type request struct {
	method, path, host string
	headers            map[string]string
	body               io.Reader
}

func call(d http.Handler, in request) *httptest.ResponseRecorder {
	req := httptest.NewRequest(in.method, in.path, in.body)
	req.Host = in.host
	for name, value := range in.headers {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	d.ServeHTTP(rec, req)
	return rec
}

// Catches: a bot that wakes a service by a GET, a HEAD, a question for the state, another path, or a method that the
// door takes for an ask; and an answer that lets another site read it.
func TestOnlyThePageAwakens(t *testing.T) {
	var writes int
	c := &clock{beginning}
	d := withHosts(map[string]Host{"service.example": {Environment: "demo", State: Asleep}}, c)
	d.writeAsk = func(context.Context, string, string) error { writes++; return nil }
	cases := []struct {
		name, method, path string
		headers            map[string]string
		status             int
	}{
		{"GET", http.MethodGet, "/", nil, http.StatusServiceUnavailable},
		{"HEAD", http.MethodHead, "/", nil, http.StatusServiceUnavailable},
		{"state", http.MethodGet, statePath, nil, http.StatusOK},
		{"HEAD of the state", http.MethodHead, statePath, nil, http.StatusServiceUnavailable},
		{"another path", http.MethodPost, "/somewhere", map[string]string{visitHead: "1"}, http.StatusServiceUnavailable},
		{"without the visit header", http.MethodPost, statePath, nil, http.StatusForbidden},
		{"cross-site", http.MethodPost, statePath, map[string]string{visitHead: "1", "Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"same-site", http.MethodPost, statePath, map[string]string{visitHead: "1", "Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"OPTIONS", http.MethodOptions, statePath, nil, http.StatusServiceUnavailable},
	}
	for _, one := range cases {
		t.Run(one.name, func(t *testing.T) {
			rec := call(d, request{method: one.method, path: one.path, host: "service.example", headers: one.headers})
			if rec.Code != one.status {
				t.Errorf("%d, want %d", rec.Code, one.status)
			}
			if writes != 0 {
				t.Errorf("wrote %d times", writes)
			}
			for name := range rec.Header() {
				if strings.HasPrefix(name, "Access-Control-Allow-") {
					t.Errorf("answered %s", name)
				}
			}
		})
	}

	var wrote int
	same := withHosts(map[string]Host{"service.example": {Environment: "demo", State: Asleep}}, c)
	same.writeAsk = func(context.Context, string, string) error { wrote++; return nil }
	rec := call(same, request{method: http.MethodPost, path: statePath, host: "service.example",
		headers: map[string]string{visitHead: "1", "Sec-Fetch-Site": "same-origin"}})
	if rec.Code != http.StatusAccepted || wrote != 1 {
		t.Errorf("same-origin: %d, wrote %d", rec.Code, wrote)
	}
}

type watched struct{ read bool }

func (w *watched) Read([]byte) (int, error) { w.read = true; return 0, io.EOF }

// Catches: the body of a request that is no ask being read.
func TestTheBodyOfAnotherMethodIsNotRead(t *testing.T) {
	c := &clock{beginning}
	d := withHosts(map[string]Host{"service.example": {Environment: "demo", State: Asleep}}, c)
	for _, one := range []request{
		{method: http.MethodPost, path: "/other", host: "service.example", headers: map[string]string{visitHead: "1"}},
		{method: http.MethodPost, path: statePath, host: "service.example"},
		{method: http.MethodPut, path: statePath, host: "service.example", headers: map[string]string{visitHead: "1"}},
	} {
		body := &watched{}
		one.body = body
		call(d, one)
		if body.read {
			t.Errorf("%s %s read the body", one.method, one.path)
		}
	}
}

// Catches: an environment named by the request being written, or a time that is no RFC 3339.
func TestTheHostNamesTheEnvironment(t *testing.T) {
	var got []string
	c := &clock{beginning}
	d := withHosts(map[string]Host{"service.example": {Environment: "demo", State: Asleep}}, c)
	d.writeAsk = func(_ context.Context, environment, at string) error {
		got = append(got, environment+" at "+at)
		return nil
	}
	rec := call(d, request{
		method: http.MethodPost, path: statePath + "?environment=elsewhere", host: "service.example",
		headers: map[string]string{visitHead: "1", "X-Ploceus-Environment": "elsewhere"},
		body:    strings.NewReader(`{"environment":"elsewhere"}`),
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("%d", rec.Code)
	}
	if len(got) != 1 || !strings.HasPrefix(got[0], "demo at ") {
		t.Fatalf("wrote %q", got)
	}
	at := strings.TrimPrefix(got[0], "demo at ")
	if _, err := time.Parse(time.RFC3339, at); err != nil || at != beginning.Format(time.RFC3339) {
		t.Errorf("wrote the time %q: %v", at, err)
	}
}

// Catches: a read or a write for every visitor of a flood.
func TestAFloodReadsAndWritesOnce(t *testing.T) {
	hosts := map[string]Host{"service.example": {Environment: "demo", State: Asleep}}
	c := &clock{beginning}

	var reads, arrived atomic.Int32
	start := make(chan struct{})
	d := newDoor()
	d.now = c.now
	d.log = func(string, bool) {}
	d.readHosts = func(context.Context) (map[string]Host, error) {
		<-start
		reads.Add(1)
		return hosts, nil
	}
	var wait sync.WaitGroup
	for range 100 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Host = "service.example"
			if arrived.Add(1) == 100 {
				close(start)
			}
			d.ServeHTTP(httptest.NewRecorder(), req)
		}()
	}
	wait.Wait()
	if reads.Load() != 1 {
		t.Errorf("read %d times", reads.Load())
	}

	var writes atomic.Int32
	d = newDoor()
	d.now = c.now
	d.log = func(string, bool) {}
	d.readHosts = func(context.Context) (map[string]Host, error) { return hosts, nil }
	d.writeAsk = func(context.Context, string, string) error { writes.Add(1); return nil }
	if rec := call(d, request{method: http.MethodGet, path: statePath, host: "service.example"}); rec.Code != http.StatusOK {
		t.Fatalf("%d", rec.Code)
	}
	for range 100 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			call(d, request{method: http.MethodPost, path: statePath, host: "service.example",
				headers: map[string]string{visitHead: "1"}})
		}()
	}
	wait.Wait()
	if writes.Load() != 1 {
		t.Errorf("wrote %d times", writes.Load())
	}
}

// Catches: visitors who come while the very first read goes on getting a plain text that never reloads, and later reads
// waiting although the last answer is there.
func TestTheFirstVisitorsWaitForTheFirstRead(t *testing.T) {
	hosts := map[string]Host{"service.example": {Environment: "demo", State: Asleep}}
	c := &clock{beginning}
	readStarted, releaseFirst, releaseLater := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	d := newDoor()
	d.now = c.now
	d.log = func(string, bool) {}
	d.warn = func(error) {}
	d.readHosts = func(context.Context) (map[string]Host, error) {
		if reads.Add(1) == 1 {
			close(readStarted)
			<-releaseFirst
		}
		return hosts, nil
	}

	type answer struct {
		rec  *httptest.ResponseRecorder
		done chan struct{}
	}
	ask := func() *answer {
		a := &answer{done: make(chan struct{})}
		go func() {
			defer close(a.done)
			a.rec = call(d, request{method: http.MethodGet, path: statePath, host: "service.example"})
		}()
		return a
	}
	first := ask()
	<-readStarted
	second := ask()
	select {
	case <-second.done:
		t.Fatal("the second visitor didn't wait for the first read")
	case <-time.After(200 * time.Millisecond):
	}
	close(releaseFirst)
	for i, a := range []*answer{first, second} {
		select {
		case <-a.done:
		case <-time.After(5 * time.Second):
			t.Fatalf("visitor %d stayed waiting", i+1)
		}
		if a.rec.Code != http.StatusOK || a.rec.Body.String() != `{"state":"asleep"}` {
			t.Errorf("visitor %d: %d %q", i+1, a.rec.Code, a.rec.Body.String())
		}
	}
	if reads.Load() != 1 {
		t.Errorf("read %d times", reads.Load())
	}

	// A later read leaves the last answer at once.
	c.at = c.at.Add(3 * time.Second)
	again := make(chan struct{})
	d.readHosts = func(context.Context) (map[string]Host, error) {
		close(again)
		<-releaseLater
		return map[string]Host{"service.example": {Environment: "demo", State: Queued}}, nil
	}
	go func() { _ = call(d, request{method: http.MethodGet, path: statePath, host: "service.example"}) }()
	<-again
	late := make(chan *httptest.ResponseRecorder, 1)
	go func() { late <- call(d, request{method: http.MethodGet, path: statePath, host: "service.example"}) }()
	select {
	case rec := <-late:
		if rec.Code != http.StatusOK || rec.Body.String() != `{"state":"asleep"}` {
			t.Errorf("while a later read runs: %d %q", rec.Code, rec.Body.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a later read kept the next visitor waiting")
	}
	close(releaseLater)
}

// Catches: a shared read that ends when the visitor who started it closes the tab, so that the visitors who wait for
// that read get the plain text that never reloads.
func TestTheFirstReadSurvivesItsVisitor(t *testing.T) {
	hosts := map[string]Host{"service.example": {Environment: "demo", State: Asleep}}
	c := &clock{beginning}
	started, release := make(chan struct{}), make(chan struct{})
	d := newDoor()
	d.now = c.now
	d.log = func(string, bool) {}
	d.warn = func(error) {}
	d.readHosts = func(ctx context.Context) (map[string]Host, error) {
		close(started)
		select {
		case <-release:
			return hosts, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, statePath, nil).WithContext(ctx)
		req.Host = "service.example"
		d.ServeHTTP(rec, req)
		first <- rec
	}()
	<-started

	second := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		second <- call(d, request{method: http.MethodGet, path: statePath, host: "service.example"})
	}()
	select {
	case rec := <-second:
		t.Fatalf("the second visitor didn't wait: %d %q", rec.Code, rec.Body.String())
	case <-time.After(200 * time.Millisecond):
	}

	cancel() // the visitor who started the read leaves
	select {
	case rec := <-second:
		t.Fatalf("the waiting visitor got %d %q while the first read still runs", rec.Code, rec.Body.String())
	case <-time.After(200 * time.Millisecond):
	}
	close(release)

	for name, visitor := range map[string]<-chan *httptest.ResponseRecorder{"first": first, "second": second} {
		select {
		case rec := <-visitor:
			if rec.Code != http.StatusOK || rec.Body.String() != `{"state":"asleep"}` {
				t.Errorf("%s: %d %q", name, rec.Code, rec.Body.String())
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s stayed waiting", name)
		}
	}
}

// Catches: more than four writes at a time, a fifth ask that waits for ever or is told that all is well, and a claim that
// keeps the environment out for ten seconds after no place came.
func TestAtMostFourAsksAreWrittenAtOnce(t *testing.T) {
	c := &clock{beginning}
	hosts := map[string]Host{}
	for i := range 5 {
		hosts[fmt.Sprintf("service%d.example", i)] = Host{Environment: fmt.Sprintf("demo%d", i), State: Asleep}
	}
	entered := make(chan string, 5)
	release := make(chan struct{})
	d := withHosts(hosts, c)
	d.writeAsk = func(_ context.Context, environment, _ string) error {
		entered <- environment
		<-release
		return nil
	}
	type result struct {
		index int
		rec   *httptest.ResponseRecorder
	}
	done := make(chan result, 5)
	for i := range 5 {
		go func() {
			done <- result{i, call(d, request{method: http.MethodPost, path: statePath, host: fmt.Sprintf("service%d.example", i),
				headers: map[string]string{visitHead: "1"}})}
		}()
	}
	written := map[string]bool{}
	for range mostAsks {
		select {
		case environment := <-entered:
			written[environment] = true
		case <-time.After(5 * time.Second):
			t.Fatal("four asks never reached a write")
		}
	}
	var fifth result
	select {
	case fifth = <-done:
	case <-time.After(askWait + 5*time.Second):
		t.Fatal("the fifth ask waited for ever")
	}
	if fifth.rec.Code != http.StatusServiceUnavailable || fifth.rec.Header().Get("Retry-After") != retryAfter {
		t.Errorf("the fifth ask: %d %q", fifth.rec.Code, fifth.rec.Header().Get("Retry-After"))
	}
	missing := fmt.Sprintf("demo%d", fifth.index)
	if written[missing] {
		t.Errorf("the fifth ask reached a write: %v", written)
	}
	d.mu.Lock()
	_, held := d.asks[missing]
	_, failed := d.failed[missing]
	d.mu.Unlock()
	if held || failed {
		t.Errorf("the claim stayed for %s: held %t failed %t", missing, held, failed)
	}
	close(release)
	for range mostAsks {
		select {
		case r := <-done:
			if r.rec.Code != http.StatusAccepted {
				t.Errorf("an ask with a place: %d", r.rec.Code)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("an ask that was written never answered")
		}
	}
	if len(written) != mostAsks {
		t.Errorf("wrote for %v", written)
	}
	// The place that came free is usable again, and the fifth environment's claim was given back.
	rec := call(d, request{method: http.MethodPost, path: statePath, host: fmt.Sprintf("service%d.example", fifth.index),
		headers: map[string]string{visitHead: "1"}})
	if rec.Code != http.StatusAccepted {
		t.Errorf("the ask after a place came free: %d", rec.Code)
	}
}

// Catches: a fifth ask that doesn't wait for a place that comes free within its five seconds.
func TestAFifthAskWaitsForAPlaceThatComesFree(t *testing.T) {
	c := &clock{beginning}
	hosts := map[string]Host{}
	for i := range 5 {
		hosts[fmt.Sprintf("service%d.example", i)] = Host{Environment: fmt.Sprintf("demo%d", i), State: Asleep}
	}
	d := withHosts(hosts, c)
	var wrote atomic.Int32
	d.writeAsk = func(context.Context, string, string) error { wrote.Add(1); return nil }
	for range mostAsks {
		d.slots <- struct{}{}
	}
	defer func() {
		for {
			select {
			case <-d.slots:
			default:
				return
			}
		}
	}()

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- call(d, request{method: http.MethodPost, path: statePath, host: "service4.example",
			headers: map[string]string{visitHead: "1"}})
	}()
	select {
	case rec := <-done:
		t.Fatalf("the fifth ask didn't wait: %d", rec.Code)
	case <-time.After(100 * time.Millisecond):
	}
	<-d.slots // one of the four places comes free
	select {
	case rec := <-done:
		if rec.Code != http.StatusAccepted || wrote.Load() != 1 {
			t.Errorf("the fifth ask: %d, wrote %d", rec.Code, wrote.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the fifth ask stayed waiting after a place came free")
	}
}

// Catches: an ask whose read, place or write outlives the one deadline of its answer, so that the visitor gets a broken
// connection instead of 202 or 503.
func TestAnAskEndsAtOneDeadline(t *testing.T) {
	const limit = 100 * time.Millisecond
	c := &clock{beginning}
	post := func(d *Door) (*httptest.ResponseRecorder, time.Duration) {
		begun := time.Now()
		rec := call(d, request{method: http.MethodPost, path: statePath, host: "service.example",
			headers: map[string]string{visitHead: "1"}})
		return rec, time.Since(begun)
	}
	fast := func(context.Context) (map[string]Host, error) {
		return map[string]Host{"service.example": {Environment: "demo", State: Asleep}}, nil
	}

	t.Run("a read", func(t *testing.T) {
		d := withHosts(nil, c)
		d.answer = limit
		var writes atomic.Int32
		d.readHosts = func(ctx context.Context) (map[string]Host, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		d.writeAsk = func(context.Context, string, string) error { writes.Add(1); return nil }
		rec, took := post(d)
		if rec.Code != http.StatusServiceUnavailable || writes.Load() != 0 || took > time.Second {
			t.Errorf("a read: %d, wrote %d, took %s", rec.Code, writes.Load(), took)
		}
	})

	t.Run("a place", func(t *testing.T) {
		d := withHosts(nil, c)
		d.answer, d.readHosts = limit, fast
		var writes atomic.Int32
		d.writeAsk = func(context.Context, string, string) error { writes.Add(1); return nil }
		for range mostAsks {
			d.slots <- struct{}{}
		}
		defer func() {
			for range mostAsks {
				<-d.slots
			}
		}()
		rec, took := post(d)
		if rec.Code != http.StatusServiceUnavailable || writes.Load() != 0 || took > time.Second {
			t.Errorf("a place: %d, wrote %d, took %s", rec.Code, writes.Load(), took)
		}
		d.mu.Lock()
		_, held := d.asks["demo"]
		d.mu.Unlock()
		if held {
			t.Error("the claim stayed after the deadline took its place")
		}
	})

	t.Run("a write", func(t *testing.T) {
		d := withHosts(nil, c)
		d.answer, d.readHosts = limit, fast
		d.writeAsk = func(ctx context.Context, _, _ string) error {
			<-ctx.Done()
			return ctx.Err()
		}
		rec, took := post(d)
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != retryAfter || took > time.Second {
			t.Errorf("a write: %d %q, took %s", rec.Code, rec.Header().Get("Retry-After"), took)
		}
	})
}

// asksVisitor is a visitor's context that says when something asks whether the visitor left.
type asksVisitor struct {
	context.Context
	once  sync.Once
	asked chan struct{}
}

func (c *asksVisitor) Done() <-chan struct{} {
	c.once.Do(func() { close(c.asked) })
	return c.Context.Done()
}

// Catches: a wait for the read of a POST that ends when the visitor who waits for it closes the tab, so that the ask is
// lost. The clock is held inside hostsNow, so the POST is in its wait before the read is let go. Whether that wait asks
// the visitor whether it left is the fault: no sleep and no field in the code for it.
func TestAPostGoesOnWhenItsVisitorLeaves(t *testing.T) {
	hosts := map[string]Host{"service.example": {Environment: "demo", State: Asleep}}
	c := &clock{beginning}
	readStarted, entered, proceed, release := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	d := newDoor()
	d.log = func(string, bool) {}
	d.warn = func(error) {}
	var reads atomic.Int32
	d.readHosts = func(ctx context.Context) (map[string]Host, error) {
		if reads.Add(1) == 1 {
			return nil, errors.New("the read can't be done")
		}
		close(readStarted)
		<-release
		return hosts, nil
	}
	// The clock is the sign: a call after the read started and before it ended is the waiting visitor's, and it holds
	// that visitor at the start of its wait.
	var held sync.Once
	d.now = func() time.Time {
		select {
		case <-readStarted:
			select {
			case <-release:
			default:
				held.Do(func() { close(entered); <-proceed })
			}
		default:
		}
		return c.at
	}
	var writes atomic.Int32
	d.writeAsk = func(context.Context, string, string) error { writes.Add(1); return nil }

	// A read that fails leaves the door without an answer and with its clock set, so that the next visitor reads the
	// clock before it waits.
	if rec := call(d, request{method: http.MethodGet, path: "/", host: "service.example"}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("the first read: %d", rec.Code)
	}
	c.at = beginning.Add(readEvery)
	// Another visitor starts the read, and holds it.
	go func() { _ = call(d, request{method: http.MethodGet, path: "/", host: "service.example"}) }()
	<-readStarted

	ctx, cancel := context.WithCancel(context.Background())
	visitor := &asksVisitor{Context: ctx, asked: make(chan struct{})}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, statePath, nil).WithContext(visitor)
		req.Host = "service.example"
		req.Header.Set(visitHead, "1")
		d.ServeHTTP(rec, req)
		done <- rec
	}()
	<-entered
	cancel() // the visitor leaves while its ask waits for the read
	close(proceed)
	close(release)

	select {
	case rec := <-done:
		if rec.Code != http.StatusAccepted || writes.Load() != 1 {
			t.Errorf("the ask of a visitor who left: %d, wrote %d", rec.Code, writes.Load())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the POST stayed waiting after its visitor left")
	}
	select {
	case <-visitor.asked:
		t.Error("the wait of the ask ended with its visitor")
	default:
	}
}

// Catches: a write of an ask that ends with the visitor who asked it, so that opening a service and leaving quickly
// wakes nothing.
func TestAnAskIsWrittenWhenItsVisitorLeaves(t *testing.T) {
	hosts := map[string]Host{"service.example": {Environment: "demo", State: Asleep}}
	c := &clock{beginning}
	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	d := withHosts(hosts, c)
	d.writeAsk = func(ctx context.Context, _, _ string) error {
		close(entered)
		<-release
		if err := ctx.Err(); err != nil {
			t.Errorf("the write ended with its visitor: %v", err)
		}
		close(finished)
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, statePath, nil).WithContext(ctx)
		req.Host = "service.example"
		req.Header.Set(visitHead, "1")
		d.ServeHTTP(rec, req)
		done <- rec
	}()
	<-entered
	cancel()
	close(release)

	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("the write stayed waiting after its visitor left")
	}
	select {
	case rec := <-done:
		if rec.Code != http.StatusAccepted {
			t.Errorf("the ask: %d", rec.Code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the POST stayed waiting after its visitor left")
	}
}

// Catches: a 200 or a 503 that a cache keeps, and a Retry-After on an answer that is no 503.
func TestNothingIsKept(t *testing.T) {
	c := &clock{beginning}
	d := withHosts(map[string]Host{"service.example": {Environment: "demo", State: Asleep}}, c)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		for _, path := range []string{"/", "/a/deep/path", statePath + "/more"} {
			rec := call(d, request{method: method, path: path, host: "service.example"})
			if rec.Code != http.StatusServiceUnavailable {
				t.Errorf("%s %s: %d", method, path, rec.Code)
			}
			if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Retry-After") != "5" {
				t.Errorf("%s %s: %q %q", method, path, rec.Header().Get("Cache-Control"), rec.Header().Get("Retry-After"))
			}
		}
	}
	rec := call(d, request{method: http.MethodGet, path: statePath, host: "service.example"})
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Retry-After") != "" {
		t.Errorf("state: %d %q %q", rec.Code, rec.Header().Get("Cache-Control"), rec.Header().Get("Retry-After"))
	}
	rec = call(d, request{method: http.MethodGet, path: "/", host: "service.example",
		headers: map[string]string{"Accept": "text/html"}})
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Cache-Control") != "no-store" ||
		rec.Header().Get("Retry-After") != "5" || rec.Header().Get("X-Robots-Tag") != "noindex" ||
		rec.Header().Get(doorHead) != "1" {
		t.Errorf("the page: %d %q %q %q %q", rec.Code, rec.Header().Get("Cache-Control"),
			rec.Header().Get("Retry-After"), rec.Header().Get("X-Robots-Tag"), rec.Header().Get(doorHead))
	}
	rec = call(d, request{method: http.MethodHead, path: statePath, host: "service.example"})
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("HEAD of the state: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
}

// Catches: the name of the environment in the page or the JSON, and a page that is not the same bytes for every host
// in the same state.
func TestItTellsNoMore(t *testing.T) {
	c := &clock{beginning}
	hosts := map[string]Host{
		"one.example": {Environment: "alpha-secret", State: Queued},
		"two.example": {Environment: "beta-secret", State: Queued},
	}
	d := withHosts(hosts, c)
	var pages [][]byte
	for _, host := range []string{"one.example", "two.example"} {
		rec := call(d, request{method: http.MethodGet, path: "/", host: host, headers: map[string]string{"Accept": "text/html"}})
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: %d", host, rec.Code)
		}
		if bytes.Contains(rec.Body.Bytes(), []byte("secret")) {
			t.Errorf("%s: the page names the environment: %s", host, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("In the queue: it starts once there is room and what it needs runs.")) {
			t.Errorf("%s: no line for queued", host)
		}
		pages = append(pages, rec.Body.Bytes())
	}
	if !bytes.Equal(pages[0], pages[1]) {
		t.Error("the page differs for two hosts in the same state")
	}
	rec := call(d, request{method: http.MethodGet, path: statePath, host: "one.example"})
	if got := rec.Body.String(); got != `{"state":"queued"}` {
		t.Errorf("the state is %q", got)
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("secret")) {
		t.Error("the JSON names the environment")
	}
}

// Catches: a read that fails taking the last good answer away, a read for every visitor of an answer that can't be
// read, and a page before the first answer.
func TestAnAnswerThatCantBeReadKeepsTheLastOne(t *testing.T) {
	c := &clock{beginning}
	hosts := map[string]Host{"service.example": {Environment: "demo", State: Asleep}}
	good := true
	var reads int
	d := newDoor()
	d.now = c.now
	d.log = func(string, bool) {}
	d.readHosts = func(context.Context) (map[string]Host, error) {
		reads++
		if !good {
			return nil, errors.New("unreadable")
		}
		return hosts, nil
	}
	if rec := call(d, request{method: http.MethodGet, path: statePath, host: "service.example"}); rec.Code != http.StatusOK {
		t.Fatalf("%d", rec.Code)
	}
	good = false
	c.at = c.at.Add(3 * time.Second)
	for range 4 {
		rec := call(d, request{method: http.MethodGet, path: statePath, host: "service.example"})
		if rec.Code != http.StatusOK || rec.Body.String() != `{"state":"asleep"}` {
			t.Errorf("after a failed read: %d %q", rec.Code, rec.Body.String())
		}
	}
	if reads != 2 {
		t.Errorf("read %d times, want the first good one and one failed read", reads)
	}

	var writes int
	d = newDoor()
	d.now = c.now
	d.log = func(string, bool) {}
	d.readHosts = func(context.Context) (map[string]Host, error) { return nil, errors.New("unreadable") }
	d.writeAsk = func(context.Context, string, string) error { writes++; return nil }
	rec := call(d, request{method: http.MethodGet, path: "/", host: "service.example",
		headers: map[string]string{"Accept": "text/html"}})
	if rec.Code != http.StatusServiceUnavailable || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Errorf("before the first answer: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), "asleep") {
		t.Errorf("before the first answer: %q", rec.Body.String())
	}
	rec = call(d, request{method: http.MethodPost, path: statePath, host: "service.example",
		headers: map[string]string{visitHead: "1"}})
	if rec.Code != http.StatusServiceUnavailable || writes != 0 {
		t.Errorf("an ask before the first answer: %d, wrote %d", rec.Code, writes)
	}
}

// Catches: a policy whose hashes are not those of the page's own script and style.
func TestThePolicyAllowsTheScriptItHas(t *testing.T) {
	c := &clock{beginning}
	d := withHosts(map[string]Host{"service.example": {Environment: "demo", State: Asleep}}, c)
	rec := call(d, request{method: http.MethodGet, path: "/", host: "service.example",
		headers: map[string]string{"Accept": "text/html"}})
	page := rec.Body.String()
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.HasPrefix(csp, "default-src 'none'") || !strings.Contains(csp, "connect-src 'self'") ||
		!strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "base-uri 'none'") {
		t.Errorf("the policy is %q", csp)
	}
	digest := func(text string) string {
		sum := sha256.Sum256([]byte(text))
		return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}
	for kind, want := range map[string]string{
		"script-src": digest(between(page, "<script>", "</script>")),
		"style-src":  digest(between(page, "<style>", "</style>")),
	} {
		if !strings.Contains(csp, kind+" "+want) {
			t.Errorf("the policy has no %s %s: %q", kind, want, csp)
		}
	}
}

// Catches: a page without a line for a state, the wrong line, or without the words that a browser and no script need.
func TestThePageSaysTheState(t *testing.T) {
	for state, line := range map[string]string{
		Asleep:   "Waking it up.",
		Queued:   "In the queue: it starts once there is room and what it needs runs.",
		Starting: "Starting.",
		Slow:     "It takes longer than usual. Whoever deployed it sees why in Ploceus.",
	} {
		page := string(pageFor(state))
		if got := between(page, `id="state" aria-live="polite">`, "</p>"); got != line {
			t.Errorf("%s: the state element says %q, want %q", state, got, line)
		}
		for _, want := range []string{line, "<title>This service is asleep</title>", "<h1>This service is asleep</h1>",
			`id="state" aria-live="polite"`, "It didn't wake.", ">Try again<",
			"Waking it takes a script: switch on JavaScript, or wake it in Ploceus."} {
			if !strings.Contains(page, want) {
				t.Errorf("%s: the page has no %q", state, want)
			}
		}
	}
}

// Catches: a log line for something that is no ask, none for an ask, or one that tells of the visitor.
func TestOneLinePerAsk(t *testing.T) {
	var logs []string
	c := &clock{beginning}
	d := withHosts(map[string]Host{
		"service.example": {Environment: "demo", State: Asleep},
		"queued.example":  {Environment: "beta", State: Queued},
	}, c)
	d.log = func(environment string, written bool) {
		logs = append(logs, fmt.Sprintf("%s %t", environment, written))
	}
	var writes int
	d.writeAsk = func(context.Context, string, string) error { writes++; return nil }

	call(d, request{method: http.MethodGet, path: "/", host: "service.example"})
	call(d, request{method: http.MethodPost, path: statePath, host: "service.example"})
	call(d, request{method: http.MethodPost, path: statePath, host: "service.example", headers: map[string]string{visitHead: "1"}})
	call(d, request{method: http.MethodPost, path: statePath, host: "service.example", headers: map[string]string{visitHead: "1"}})
	call(d, request{method: http.MethodPost, path: statePath, host: "queued.example", headers: map[string]string{visitHead: "1"}})

	want := []string{"demo true", "demo false", "beta false"}
	if fmt.Sprint(logs) != fmt.Sprint(want) || writes != 1 {
		t.Errorf("logged %q, wrote %d, want %q and one write", logs, writes, want)
	}
}

// Catches: a server without the limits of a door.
func TestTheLimits(t *testing.T) {
	server := newDoor().server(":0")
	if server.ReadHeaderTimeout != 5*time.Second || server.WriteTimeout != 10*time.Second ||
		server.IdleTimeout != time.Minute || server.MaxHeaderBytes != 16<<10 {
		t.Errorf("the limits are %v %v %v %d", server.ReadHeaderTimeout, server.WriteTimeout, server.IdleTimeout, server.MaxHeaderBytes)
	}
}

// Catches: an unknown host answered, and a host not taken lower case, without its port and without its last dot.
func TestTheHostOfARequest(t *testing.T) {
	c := &clock{beginning}
	d := withHosts(map[string]Host{"service.example": {Environment: "demo", State: Asleep}}, c)
	for _, host := range []string{"SERVICE.EXAMPLE", "service.example:8080", "service.example."} {
		if rec := call(d, request{method: http.MethodGet, path: statePath, host: host}); rec.Code != http.StatusOK {
			t.Errorf("%s: %d", host, rec.Code)
		}
	}
	rec := call(d, request{method: http.MethodGet, path: statePath, host: "other.example"})
	if rec.Code != http.StatusNotFound || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") || strings.Count(strings.TrimSpace(rec.Body.String()), "\n") != 0 {
		t.Errorf("an unknown host: %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
}

// Catches: /healthz taking the path of a sleeping host for the kubelet's check, or asking the ConfigMap when the
// kubelet calls it.
func TestHealthOnlyForAnAddress(t *testing.T) {
	c := &clock{beginning}
	d := newDoor()
	d.now = c.now
	d.log = func(string, bool) {}
	d.warn = func(error) {}
	var reads int
	d.readHosts = func(context.Context) (map[string]Host, error) {
		reads++
		return nil, errors.New("not read")
	}
	if rec := call(d, request{method: http.MethodGet, path: "/healthz", host: "10.0.0.5:8080"}); rec.Code != http.StatusOK || rec.Body.String() != "ok\n" {
		t.Errorf("an address: %d %q", rec.Code, rec.Body.String())
	}
	if reads != 0 {
		t.Errorf("the kubelet's check read the ConfigMap %d times", reads)
	}
	if rec := call(d, request{method: http.MethodGet, path: "/healthz", host: "service.example"}); rec.Code != http.StatusServiceUnavailable || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Errorf("a name that can't be read: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	hosts := map[string]Host{"service.example": {Environment: "demo", State: Asleep}}
	sleeping := withHosts(hosts, c)
	if rec := call(sleeping, request{method: http.MethodGet, path: "/healthz", host: "service.example"}); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "5" {
		t.Errorf("a sleeping name: %d %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	rec := call(sleeping, request{method: http.MethodGet, path: "/healthz", host: "service.example",
		headers: map[string]string{"Accept": "text/html"}})
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "This service is asleep") {
		t.Errorf("a sleeping name in a browser: %d %q", rec.Code, rec.Body.String())
	}
}

// Catches: a write that failed answered as if it had been made, or a write made again for every visitor while the
// first ten seconds after it failed are not over.
func TestAFailedWriteIsToldAndKept(t *testing.T) {
	c := &clock{beginning}
	d := withHosts(map[string]Host{"service.example": {Environment: "demo", State: Asleep}}, c)
	var writes int
	d.writeAsk = func(context.Context, string, string) error {
		writes++
		if writes == 1 {
			return errors.New("refused")
		}
		return nil
	}
	post := func() *httptest.ResponseRecorder {
		return call(d, request{method: http.MethodPost, path: statePath, host: "service.example",
			headers: map[string]string{visitHead: "1"}})
	}
	rec := post()
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "5" {
		t.Fatalf("a failed write: %d %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	c.at = c.at.Add(time.Second)
	if rec = post(); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "5" || writes != 1 {
		t.Errorf("the next ask: %d %q, wrote %d", rec.Code, rec.Header().Get("Retry-After"), writes)
	}
	c.at = c.at.Add(askEvery)
	if rec = post(); rec.Code != http.StatusAccepted || writes != 2 {
		t.Errorf("after ten seconds: %d, wrote %d", rec.Code, writes)
	}
}

// Catches: the door reading another ConfigMap than the one the waker writes, patching another than the one it keeps,
// calling both without the namespace of the installation, or calling anything else.
func TestTheDoorReadsOneMapAndPatchesAnother(t *testing.T) {
	c := kubetest.Fake(t)
	hosts := `{"service.example":{"environment":"demo","state":"asleep"}}`
	c.Put(doorNS, HostsMap, map[string]string{HostsKey: hosts})
	c.Put(doorNS, AsksMap, map[string]string{})
	k, err := kube.Admin()
	if err != nil {
		t.Fatal(err)
	}
	k.Limit = kube.RunLimit
	read, err := kubeHosts(context.Background(), k)
	if err != nil || read["service.example"].Environment != "demo" || read["service.example"].State != Asleep {
		t.Fatalf("read %v, %v", read, err)
	}
	at := beginning.Format(time.RFC3339)
	if err := kubeAsk(context.Background(), k, "demo", at); err != nil {
		t.Fatal(err)
	}
	calls := c.Calls()
	want := []string{
		"-n " + doorNS + " get -o json configmap " + HostsMap,
		`-n ` + doorNS + ` patch configmap ` + AsksMap + ` --type=merge -p {"data":{"demo":"` + at + `"}}`,
	}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Errorf("called %q, want %q", calls, want)
	}
	if cm := c.ConfigMap(doorNS, AsksMap); cm == nil || cm.Data["demo"] != at {
		t.Errorf("the asks map holds %v", cm)
	}
}
