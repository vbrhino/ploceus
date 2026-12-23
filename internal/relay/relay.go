package relay

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The relay listens on the ports of a workload in the cluster and hands every connection to a laptop. The laptop keeps a
// few spare links open, one connection each, through kubectl port-forward. Per link, a line at a time:
//
//	laptop  link
//	relay   ping            laptop  pong           while it is spare, so both sides notice when the other is gone
//	relay   open 8080       laptop  ok | refused   after the laptop connected to its own port
//
// After ok the link carries that one connection, in both directions as chunks: two bytes length, then the data. Length 0
// ends a direction. A port-forward closes completely soon after either side stops sending, so half-close can't be left to
// it, and a link that breaks without that end is passed on as a reset instead of as complete data.
const (
	spareLinks  = 8
	maxLinks    = 64  // spare ones the relay keeps
	maxIncoming = 512 // connections at the same time, waiting ones included
	chunkSize   = 16 << 10
	pingEvery   = 3 * time.Second
	Silence     = 10 * time.Second // after which the other side counts as gone
)

type Relay struct {
	ping, silence time.Duration
	waiting       chan *incoming
	slots, links  chan struct{}
	mu            sync.Mutex
	heard         time.Time
	open          map[net.Conn]bool
}

type incoming struct {
	port   int
	answer chan answer
}

type answer struct {
	link    net.Conn // nil: try another one, or give up when refused
	refused bool
}

func New(ping, silence time.Duration) *Relay {
	return &Relay{ping: ping, silence: silence, waiting: make(chan *incoming), slots: make(chan struct{}, maxIncoming),
		links: make(chan struct{}, maxLinks), open: map[net.Conn]bool{}}
}

// Main runs in the cluster: relay <control port> <port>..., or as readiness probe: relay ready <control port>.
func Main(args []string) error {
	if len(args) == 2 && args[0] == "ready" {
		return askReady(net.JoinHostPort("127.0.0.1", args[1]))
	}
	if len(args) == 0 {
		return errors.New("use: relay <control port> <port> [<port>]")
	}
	control, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", args[0]))
	if err != nil {
		return err
	}
	ports := map[int]net.Listener{}
	for _, arg := range args[1:] {
		port, err := strconv.Atoi(arg)
		if err != nil {
			return err
		}
		l, err := net.Listen("tcp", ":"+arg)
		if err != nil {
			return err
		}
		ports[port] = l
	}
	return New(pingEvery, Silence).Run(context.Background(), control, ports)
}

// Run serves the ports and the control listener until one of them fails. The end of ctx resets the control connections.
func (r *Relay) Run(ctx context.Context, control net.Listener, ports map[int]net.Listener) error {
	ended := make(chan error, len(ports)+1) // without one of its ports the relay is broken: end, so that the pod restarts
	for port, l := range ports {
		go func() { ended <- serve(l, func(c net.Conn) { r.receive(c, port) }) }()
	}
	go r.watch(ctx)
	go func() {
		ended <- serve(control, func(c net.Conn) {
			context.AfterFunc(ctx, func() { reset(c) }) // like the end of the process
			r.link(c)
		})
	}()
	return <-ended
}

func serve(l net.Listener, handle func(net.Conn)) error {
	for {
		c, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			return err
		}
		if err != nil {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		go handle(c)
	}
}

func (r *Relay) Connected() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Since(r.heard) < r.silence
}

func (r *Relay) hear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.heard = time.Now()
}

// watch breaks the connections of a laptop that vanished; its network wouldn't tell for a long time.
func (r *Relay) watch(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(r.silence / 10):
		}
		if r.Connected() {
			continue
		}
		r.mu.Lock()
		for c := range r.open {
			reset(c)
		}
		r.mu.Unlock()
	}
}

func (r *Relay) receive(c net.Conn, port int) {
	select {
	case r.slots <- struct{}{}:
		defer func() { <-r.slots }()
	default:
		reset(c)
		return
	}
	in := &incoming{port, make(chan answer, 1)}
	limit := time.NewTimer(r.silence)
	defer limit.Stop()
	for {
		select {
		case r.waiting <- in:
		case <-limit.C:
			reset(c)
			return
		}
		a := <-in.answer
		if a.refused {
			reset(c)
			return
		}
		if a.link == nil { // nothing was sent yet, so another link can take over
			continue
		}
		r.mu.Lock()
		r.open[c], r.open[a.link] = true, true
		r.mu.Unlock()
		splice(c, a.link)
		r.mu.Lock()
		delete(r.open, c)
		delete(r.open, a.link)
		r.mu.Unlock()
		return
	}
}

// link serves one spare link until it carries a connection or breaks.
func (r *Relay) link(c net.Conn) {
	_ = c.SetDeadline(time.Now().Add(r.silence))
	switch line, _ := readLine(c); line {
	case "link":
	case "ready":
		fmt.Fprintln(c, map[bool]string{true: "yes", false: "no"}[r.Connected()])
		fallthrough
	default:
		c.Close()
		return
	}
	select {
	case r.links <- struct{}{}:
		defer func() { <-r.links }()
	default:
		c.Close()
		return
	}
	for r.ask(c, "ping") == "pong" {
		r.hear()
		select {
		case <-time.After(r.ping):
		case in := <-r.waiting:
			switch r.ask(c, "open "+strconv.Itoa(in.port)) {
			case "ok":
				r.hear()
				_ = c.SetDeadline(time.Time{})
				in.answer <- answer{link: c}
				return
			case "refused":
				in.answer <- answer{refused: true}
			default:
				c.Close()
				in.answer <- answer{}
				return
			}
		}
	}
	c.Close()
}

func (r *Relay) ask(c net.Conn, question string) string {
	_ = c.SetDeadline(time.Now().Add(r.silence))
	if _, err := fmt.Fprintln(c, question); err != nil {
		return ""
	}
	line, _ := readLine(c)
	return line
}

func askReady(address string) error {
	c, err := net.DialTimeout("tcp4", address, time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(time.Second))
	fmt.Fprintln(c, "ready")
	if line, _ := readLine(c); line != "yes" {
		return errors.New("no laptop is connected")
	}
	return nil
}

// readLine reads no further than the line: what follows can already be data.
func readLine(c net.Conn) (string, error) {
	var line []byte
	one := make([]byte, 1)
	for len(line) < 64 {
		if _, err := io.ReadFull(c, one); err != nil {
			return "", err
		}
		if one[0] == '\n' {
			return string(line), nil
		}
		line = append(line, one[0])
	}
	return "", errors.New("line too long")
}

func reset(c net.Conn) {
	if t, ok := c.(*net.TCPConn); ok {
		_ = t.SetLinger(0)
	}
	c.Close()
}

// splice joins an ordinary connection to a link until both directions ended, or breaks both.
func splice(plain, link net.Conn) {
	done := make(chan error, 2)
	go func() { done <- wrap(link, plain) }()
	go func() { done <- unwrap(plain, link) }()
	for range 2 {
		if err := <-done; err != nil {
			reset(plain)
			reset(link)
		}
	}
	plain.Close()
	link.Close()
}

func wrap(link io.Writer, plain io.Reader) error {
	buffer := make([]byte, 2+chunkSize)
	for {
		n, err := plain.Read(buffer[2:])
		if n > 0 || err == io.EOF {
			binary.BigEndian.PutUint16(buffer, uint16(n))
			if _, err := link.Write(buffer[:2+n]); err != nil {
				return err
			}
		}
		if err == io.EOF && n == 0 {
			return nil
		}
		if err != nil && err != io.EOF {
			return err
		}
	}
}

func unwrap(plain net.Conn, link io.Reader) error {
	buffer := make([]byte, chunkSize)
	for {
		if _, err := io.ReadFull(link, buffer[:2]); err != nil {
			return err
		}
		n := int(binary.BigEndian.Uint16(buffer))
		if n == 0 {
			if half, ok := plain.(interface{ CloseWrite() error }); ok {
				_ = half.CloseWrite()
			}
			return nil
		}
		if n > chunkSize {
			return errors.New("not a chunk")
		}
		if _, err := io.ReadFull(link, buffer[:n]); err != nil {
			return err
		}
		if _, err := plain.Write(buffer[:n]); err != nil {
			return err
		}
	}
}

// Laptop keeps spare links to a relay and connects them to ports on this machine.
type Laptop struct {
	Dial    func() (net.Conn, error)
	Ports   map[int]int // port in the cluster -> port here; nothing else can be reached
	Silence time.Duration
	mu      sync.Mutex
	heard   time.Time
}

func (l *Laptop) LastHeard() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.heard
}

func (l *Laptop) Run(ctx context.Context) {
	var all sync.WaitGroup
	for range spareLinks {
		all.Go(func() {
			for ctx.Err() == nil {
				c, err := l.Dial()
				if err == nil {
					var plain net.Conn
					if plain, err = l.spare(ctx, c); err == nil {
						all.Go(func() {
							defer context.AfterFunc(ctx, func() { reset(plain); reset(c) })()
							splice(plain, c)
						})
						continue
					}
					c.Close()
				}
				select {
				case <-ctx.Done():
				case <-time.After(200 * time.Millisecond):
				}
			}
		})
	}
	all.Wait()
}

// spare answers the relay until a connection comes in, and returns the local side of it.
func (l *Laptop) spare(ctx context.Context, c net.Conn) (net.Conn, error) {
	defer context.AfterFunc(ctx, func() { c.Close() })()
	say := func(line string) { fmt.Fprintln(c, line) }
	_ = c.SetDeadline(time.Now().Add(l.Silence))
	say("link")
	for {
		line, err := readLine(c)
		if err != nil {
			return nil, err
		}
		l.mu.Lock()
		l.heard = time.Now()
		l.mu.Unlock()
		_ = c.SetDeadline(time.Now().Add(l.Silence))
		wanted, open := strings.CutPrefix(line, "open ")
		if !open {
			say("pong")
			continue
		}
		port, _ := strconv.Atoi(wanted)
		if l.Ports[port] == 0 {
			say("refused")
			continue
		}
		plain, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(l.Ports[port])), l.Silence/3)
		if err != nil {
			say("refused")
			continue
		}
		if _, err := fmt.Fprintln(c, "ok"); err != nil {
			reset(plain)
			return nil, err
		}
		_ = c.SetDeadline(time.Time{})
		return plain, nil
	}
}
