package kubetest

// What `kubectl exec` asks of a pod. Unlike every other command this is no call with an answer: input and
// output go as they come, and the fake has to notice when the kubectl process is gone. So the kubectl of a test
// connects to a listener of the cluster of its own, and the two carry frames over it. Input has a second connection,
// so that it may wait for the function while the first one still shows when the process ends.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
)

// fakeExec is where the kubectl of a test finds the cluster of an exec.
const fakeExec = "PLOCEUS_FAKE_EXEC"

// Exec is one kubectl exec as the function of a test sees it.
type Exec struct {
	NS, Pod, Container string
	Args               []string
	In                 io.Reader
	Out, Err           io.Writer
	// Gone closes when the kubectl process ends before the function does, killed or of its own accord.
	Gone <-chan struct{}
}

// OnExec says what happens when kubectl execs into a pod of the fake. What the function returns is the exit
// code of kubectl.
func (c *Cluster) OnExec(do func(e Exec) int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handler = do
}

// Cut breaks the line of the n-th exec from here on after `after` bytes of output: nothing more comes to the
// caller, Gone closes, and kubectl ends with 1 saying so. With quiet it ends with 0 and not a word.
func (c *Cluster) Cut(n int, after int64, quiet bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cut = &broken{n: n, after: after, quiet: quiet}
}

// CutInput breaks the line of the n-th exec from here on after `after` bytes of input reached the function.
func (c *Cluster) CutInput(n int, after int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cutIn = &broken{n: n, after: after}
}

// broken is a line that is set to go at a count of bytes.
type broken struct {
	n     int
	after int64
	quiet bool
}

// take is the break of the n-th exec from here on, nil while nothing has counted that far.
func (c *Cluster) take(to **broken) *broken {
	if *to == nil {
		return nil
	}
	(*to).n--
	if (*to).n > 0 {
		return nil
	}
	at := *to
	*to = nil
	return at
}

// execCall is what the kubectl of a test sends ahead of its stream.
type execCall struct {
	Args      []string // as kubectl was called, for Calls
	NS, Pod   string
	Container string
	Input     string // where the cluster fetches the input, empty without -i
	Command   []string
	input     bool // -i was given
}

// execOf takes the namespace, the pod, the container and the command out of the arguments of kubectl.
func execOf(all []string) (execCall, bool) {
	q := execCall{Args: all}
	args := all
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if args[0] == "-n" && len(args) > 1 {
			q.NS, args = args[1], args[2:]
			continue
		}
		args = args[1:]
	}
	if len(args) < 2 || args[0] != "exec" {
		return q, false
	}
	args = args[1:]
	for len(args) > 0 {
		a := args[0]
		args = args[1:]
		switch {
		case a == "--":
			q.Command, args = args, nil
		case a == "-i" || a == "-it" || a == "-ti" || a == "--stdin":
			q.input = true
		case a == "-c" && len(args) > 0:
			q.Container, args = args[0], args[1:]
		case q.Pod == "":
			q.Pod = a
		default:
			q.Command, args = append([]string{a}, args...), nil
		}
	}
	return q, q.Pod != ""
}

// asExec is the kubectl of a test that execs: it carries the call to the cluster over a connection of its own,
// so that input and output go as they come and the cluster sees when this process is killed.
func asExec(addr string) int {
	q, ok := execOf(os.Args[1:])
	if !ok {
		fmt.Fprintln(os.Stderr, "error: "+strings.Join(os.Args[1:], " ")+" is no exec")
		return 1
	}
	if q.input {
		line, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 1
		}
		defer line.Close()
		q.Input = line.Addr().String()
		go sendInput(line)
	}
	conn, err := net.Dial("tcp4", addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	defer conn.Close()
	head, _ := json.Marshal(q)
	if _, err := conn.Write(append(head, '\n')); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	r := bufio.NewReader(conn)
	for {
		kind, body, err := readFrame(r)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error: unexpected EOF")
			return 1
		}
		switch kind {
		case 'o':
			_, _ = os.Stdout.Write(body)
		case 'e':
			_, _ = os.Stderr.Write(body)
		case 'x':
			code, _ := strconv.Atoi(string(body))
			return code
		}
	}
}

// sendInput carries what this process reads to the cluster, once that comes for it.
func sendInput(line net.Listener) {
	conn, err := line.Accept()
	if err != nil {
		return
	}
	buf := make([]byte, 32<<10)
	for {
		n, err := os.Stdin.Read(buf)
		if n > 0 && writeFrame(conn, 'i', buf[:n]) != nil {
			return
		}
		if err != nil {
			break
		}
	}
	_ = writeFrame(conn, 'i', nil) // nothing more comes; without this the line went
}

// writeFrame sends one piece of the stream between the kubectl of a test and its cluster: o and e go out, i comes
// in and is empty at its end, and x ends it all with the exit code.
func writeFrame(w io.Writer, kind byte, body []byte) error {
	out := bufio.NewWriter(w)
	fmt.Fprintf(out, "%c %d\n", kind, len(body))
	_, _ = out.Write(body)
	_ = out.WriteByte('\n')
	return out.Flush() // with the first error of them all
}

// readFrame is the next piece of that stream.
func readFrame(r *bufio.Reader) (byte, []byte, error) {
	head, err := r.ReadBytes('\n')
	if err != nil {
		return 0, nil, err
	}
	if len(head) < 4 || head[1] != ' ' || head[len(head)-1] != '\n' {
		return 0, nil, fmt.Errorf("the fake cluster said %q", head)
	}
	n, err := strconv.Atoi(string(head[2 : len(head)-1]))
	if err != nil {
		return 0, nil, err
	}
	body := make([]byte, n+1)
	if _, err := io.ReadFull(r, body); err != nil {
		return 0, nil, err
	}
	if body[n] != '\n' {
		return 0, nil, fmt.Errorf("the fake cluster left out the end of %d bytes", n)
	}
	return head[0], body[:n], nil
}

// stream is one exec between the cluster and the kubectl of a test.
type stream struct {
	conn   net.Conn // what goes out; it ends with the kubectl process
	input  *bufio.Reader
	gone   chan struct{} // closes once nothing more comes of this exec
	once   sync.Once
	mu     sync.Mutex // over what goes out, held while the caller doesn't read it; input never takes it
	said   int64      // bytes of output that reached the caller
	got    int64      // bytes of input that reached the function
	at, in *broken    // where the line goes, of output and of input
	cur    []byte     // read in, not asked for yet
	bad    error      // how reading input ended
}

// asked is what an exec needs of the cluster: that the pod runs, and which break the test set for this one.
// What it returns is why the exec is refused and the function is not called, empty when it goes ahead.
func (c *Cluster) asked(q execCall, s *stream) (string, func(Exec) int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, strings.Join(q.Args, " "))
	s.at, s.in = c.take(&c.cut), c.take(&c.cutIn)
	pod := c.pods.of(q.NS, q.Pod)
	switch {
	case pod == nil:
		return fmt.Sprintf("Error from server (NotFound): pods %q not found", q.Pod), nil
	case said(pod, "status", "phase") != "Running":
		return fmt.Sprintf("error: unable to upgrade connection: container not found (%q)", q.Container), nil
	case c.handler == nil:
		return "error: the test set no handler for exec", nil
	}
	return "", c.handler
}

// serveExec answers one kubectl exec of a test.
func (c *Cluster) serveExec(conn net.Conn) {
	c.keep(conn)
	defer func() {
		c.drop(conn)
		conn.Close()
	}()
	r := bufio.NewReader(conn)
	head, err := r.ReadBytes('\n')
	if err != nil {
		return
	}
	var q execCall
	if err := json.Unmarshal(head, &q); err != nil {
		return
	}
	s := &stream{conn: conn, gone: make(chan struct{})}
	why, do := c.asked(q, s)
	if why != "" {
		s.refuse(why)
		return
	}
	if q.Input == "" {
		s.bad = io.EOF // without -i there is no input
	} else {
		in, err := net.Dial("tcp4", q.Input)
		if err != nil {
			return // the process is gone already
		}
		c.keep(in)
		defer func() {
			c.drop(in)
			in.Close()
		}()
		s.input = bufio.NewReader(in)
	}
	go func() {
		_, _ = io.Copy(io.Discard, r) // nothing comes here: it ends with the process, killed or of its own accord
		s.off()
	}()
	s.cutAtOnce()
	code := do(Exec{NS: q.NS, Pod: q.Pod, Container: q.Container, Args: q.Command,
		In: reader{s}, Out: writer{s, 'o'}, Err: writer{s, 'e'}, Gone: s.gone})
	s.end(code)
}

// cutAtOnce breaks a line that is set to go before the first byte.
func (s *stream) cutAtOnce() {
	if s.at != nil && s.at.after <= 0 {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.goAt(s.at)
	}
	if s.in != nil && s.in.after <= 0 {
		s.cutInput()
	}
}

// write sends what the function wrote, up to where the line is set to go.
func (s *stream) write(kind byte, p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if passed(s.gone) {
		return len(p), nil
	}
	n := len(p)
	if s.at != nil && s.said+int64(n) > s.at.after {
		n = max(0, int(s.at.after-s.said))
	}
	if n > 0 {
		if err := s.frame(kind, p[:n]); err != nil {
			s.off()
			return 0, err
		}
		s.said += int64(n)
	}
	if s.at != nil && s.said >= s.at.after {
		s.goAt(s.at)
	}
	return n, nil
}

// read takes what the caller of kubectl sent, up to where the line is set to go.
func (s *stream) read(p []byte) (int, error) {
	if s.bad != nil {
		return 0, s.bad
	}
	for len(s.cur) == 0 {
		_, body, err := readFrame(s.input)
		if err != nil {
			s.off() // before the function sees the end, so that it can tell this from a whole input
		}
		if err != nil || len(body) == 0 {
			s.bad = io.EOF
			return 0, s.bad
		}
		s.cur = body
	}
	n := min(len(p), len(s.cur))
	if s.in != nil && s.got+int64(n) > s.in.after {
		n = int(s.in.after - s.got)
	}
	copy(p[:n], s.cur)
	s.cur, s.got = s.cur[n:], s.got+int64(n)
	if s.in != nil && s.got >= s.in.after {
		s.cutInput()
	}
	return n, nil
}

// cutInput breaks the line at once, also while output waits for a caller that doesn't read: the kubectl of the
// test says itself that its connection went.
func (s *stream) cutInput() {
	s.bad = io.ErrUnexpectedEOF
	s.off()
	s.conn.Close()
}

// goAt breaks the line: the caller gets no more, and kubectl ends as the real one does when its connection
// goes. Whoever counts the bytes that went holds the lock of the stream.
func (s *stream) goAt(at *broken) {
	if at == nil || passed(s.gone) {
		return
	}
	code := "1"
	if at.quiet {
		code = "0"
	} else {
		_ = s.frame('e', []byte("error: unexpected EOF\n"))
	}
	_ = s.frame('x', []byte(code))
	s.off()
}

// refuse is what kubectl says of an exec it won't carry out.
func (s *stream) refuse(why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.frame('e', []byte(why+"\n"))
	_ = s.frame('x', []byte("1"))
	s.off()
}

// end tells the kubectl of the test how its command ended, as the real one says it.
func (s *stream) end(code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if passed(s.gone) {
		return
	}
	if code != 0 {
		_ = s.frame('e', []byte(fmt.Sprintf("command terminated with exit code %d\n", code)))
	}
	_ = s.frame('x', []byte(strconv.Itoa(code)))
	s.off()
}

// frame carries one piece of the stream to the kubectl of the test.
func (s *stream) frame(kind byte, body []byte) error { return writeFrame(s.conn, kind, body) }

// off says that nothing more comes of this exec.
func (s *stream) off() { s.once.Do(func() { close(s.gone) }) }

// passed says whether a channel is closed.
func passed(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// writer is one side of what the function of a test writes.
type writer struct {
	s    *stream
	kind byte
}

func (w writer) Write(p []byte) (int, error) { return w.s.write(w.kind, p) }

// reader is what the caller of kubectl sends.
type reader struct{ s *stream }

func (r reader) Read(p []byte) (int, error) { return r.s.read(p) }

// keep and drop follow the connections of execs, so that a test that ends can close what goes on in them.
func (c *Cluster) keep(conn net.Conn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.conns[conn] = struct{}{}
}

func (c *Cluster) drop(conn net.Conn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.conns, conn)
}

// closeExecs ends every exec that goes on when its test is through.
func (c *Cluster) closeExecs() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for conn := range c.conns {
		conn.Close()
	}
	c.conns = map[net.Conn]struct{}{}
}
