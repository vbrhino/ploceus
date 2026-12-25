package deploy

import (
	"bytes"
	"io"
	"strings"
	"sync"
	"time"
)

const (
	printLimit = 5 << 20  // in a pod: below the size at which a node starts a new log file, so the first lines stay
	longLine   = 64 << 10 // a longer one is printed in pieces
	shortest   = 4        // a shorter value is no secret, and would hit ordinary words
)

// printer prints what a deploy says, line by line, with *** for the values of variables. A value that a command encoded
// is not found.
type printer struct {
	mu             sync.Mutex
	to             io.Writer
	values         []string
	kept           []string // masked beside the values, whatever hide is told later
	longest        int
	limit, written int // limit 0 is none
	cut            bool
	own            stream // of what the deploy says itself
}

// stream holds the line that one source is writing. Stdout and stderr of a command each have their own, so that the one
// can't split a value of the other.
type stream struct {
	p       *printer
	buf     []byte
	covered []bool // what of buf is part of a value
}

// hidden is what of the values is looked for: every line of them on its own.
func hidden(values []string) (all []string) {
	for _, v := range values {
		for line := range strings.SplitSeq(v, "\n") {
			if line = strings.TrimSpace(line); len(line) >= shortest { // a vault often keeps a line break behind a value
				all = append(all, line)
			}
		}
	}
	return all
}

// cover marks every place of every value, also where two overlap.
func cover(text []byte, covered []bool, values []string) {
	for _, v := range values {
		for from := 0; ; {
			i := bytes.Index(text[from:], []byte(v))
			if i < 0 {
				break
			}
			for j := range len(v) {
				covered[from+i+j] = true
			}
			from += i + 1
		}
	}
}

func stars(text []byte, covered []bool) string {
	var b strings.Builder
	for i := range text {
		switch {
		case !covered[i]:
			b.WriteByte(text[i])
		case i == 0 || !covered[i-1]:
			b.WriteString("***")
		}
	}
	return b.String()
}

// masked is text with *** for the values, which come from hidden.
func masked(text string, values []string) string {
	covered := make([]bool, len(text))
	cover([]byte(text), covered, values)
	return stars([]byte(text), covered)
}

// newPrinter prints to to, and stops after limit bytes when that isn't 0.
func newPrinter(to io.Writer, limit int) *printer {
	p := &printer{to: to, limit: limit}
	p.own.p = p
	return p
}

func (p *printer) hide(values []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.values, p.longest = append(hidden(values), p.kept...), 0
	for _, v := range p.values {
		p.longest = max(p.longest, len(v))
	}
}

// keep has a value masked from here on, also after the next hide.
func (p *printer) keep(value string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.kept = append(p.kept, value)
	p.values, p.longest = append(p.values, value), max(p.longest, len(value))
}

type maskedError struct {
	text string
	err  error
}

func (e maskedError) Error() string { return e.text }
func (e maskedError) Unwrap() error { return e.err }

// hideIn masks what an error says, which can quote what a program printed. What it wraps stays.
func (p *printer) hideIn(err error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if text := masked(err.Error(), p.values); text != err.Error() {
		return maskedError{text, err}
	}
	return err
}

func (p *printer) Write(b []byte) (int, error) { return p.own.Write(b) }

func (p *printer) flush() { _ = p.own.Close() }

func (s *stream) Write(b []byte) (int, error) {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	s.buf = append(s.buf, b...)
	s.covered = append(s.covered, make([]bool, len(b))...)
	for {
		window := min(len(s.buf), longLine+s.p.longest)
		end := bytes.IndexByte(s.buf[:window], '\n') + 1
		keep := 0
		if end == 0 {
			if window < longLine+s.p.longest {
				return len(b), nil
			}
			end, keep = window, max(s.p.longest-1, 0) // a value that goes on lies whole in the next piece
		}
		cover(s.buf[:end], s.covered[:end], s.p.values)
		s.emit(end - keep)
	}
}

// Close prints a last line that has no end.
func (s *stream) Close() error {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	if len(s.buf) > 0 {
		cover(s.buf, s.covered, s.p.values)
		s.emit(len(s.buf))
	}
	return nil
}

func (s *stream) emit(n int) {
	s.p.print(stars(s.buf[:n], s.covered[:n]))
	s.buf, s.covered = s.buf[n:], s.covered[n:]
}

// print writes until the limit, and after it only the lines that name a step.
func (p *printer) print(text string) {
	if p.limit > 0 && (p.cut || p.written+len(text) > p.limit) {
		if !p.cut {
			p.cut = true
			_, _ = io.WriteString(p.to, "\noutput is cut here\n")
		}
		if !announces(strings.TrimSuffix(text, "\n")) {
			return
		}
	}
	p.written += len(text)
	_, _ = io.WriteString(p.to, text)
}

// announces says whether a line names a step. Helm and others print arrows too, so it has to have the time.
func announces(line string) bool {
	m := stepLine.FindStringSubmatch(line)
	if m == nil {
		return false
	}
	_, err := time.Parse(time.RFC3339, m[1])
	return err == nil
}

type unbuffered struct{ io.Writer }

func (unbuffered) Close() error { return nil }

// piped gives one stream of a program its own lines in out. Close it when the program has ended.
func piped(out io.Writer) io.WriteCloser {
	if p, ok := out.(*printer); ok {
		return &stream{p: p}
	}
	return unbuffered{out}
}
