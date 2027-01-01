package offload

// A test run in a pod leaves JUnit XML reports in the folder: a *.xml file per
// suite, of its own accord or by the runner.

import (
	"cmp"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/vbrhino/ploceus/internal/kube"
)

// The limits of what is read, as variables so that a test can lower them.
var (
	maxReports    = 5_000           // *.xml files that are read
	maxReportSize = int64(20 << 20) // bytes of one of them
	maxNesting    = 1_000           // elements in one another
	maxFailed     = 20              // failed tests that come back
	maxText       = 1 << 10         // bytes of the text of one failure that are kept
	maxRemarks    = 20              // remarks that come back, and one that counts the others
)

// textSize is how many bytes every text that comes out of a report may have.
const textSize = 200

// Results is what the reports of a folder say about the tests that ran.
type Results struct {
	Total   int          // the testcases that were read
	Skipped int          // of them, those that were skipped
	Failed  []FailedTest // at most maxFailed, the first in the order of the paths
	More    int          // failed ones left out of Failed
	Remarks []string     // what couldn't be read, each naming its file; at most maxRemarks, then one with how many more
}

// FailedTest is one testcase that didn't pass.
type FailedTest struct {
	Suite, Name, Why, File string
}

// Tests reads every *.xml report in the folder and below it. A report is text
// that came from a pod: it is read as a stream and within limits, what can't be
// read is a remark, and no content of one comes into a remark.
func Tests(root *os.Root) Results {
	var r Results
	for n, p := range r.reports(root) {
		if n >= maxReports {
			r.remark(p, fmt.Sprintf("more than %d *.xml files, so this one and what follows isn't read", maxReports))
			break
		}
		r.read(root, p, maxReportSize)
	}
	if more := len(r.Remarks) - maxRemarks; more > 0 {
		r.Remarks = append(r.Remarks[:maxRemarks], fmt.Sprintf("%d remarks more", more))
	}
	return r
}

// reports is the path of every *.xml file in the folder and below it, in the
// order of the paths. Regular files only: no link is followed, and none is
// among them.
func (r *Results) reports(root *os.Root) []string {
	var all []string
	walk := func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			if d != nil && d.IsDir() {
				r.remark(p, "the folder can't be read")
				return fs.SkipDir
			}
			r.remark(p, "can't be read")
		case d.IsDir():
			// No link on the way down: os.Root follows one that stays inside.
			if _, err := lstat(root, p); err != nil {
				r.remark(p, "the folder can't be read")
				return fs.SkipDir
			}
		case d.Type().IsRegular() && strings.HasSuffix(p, ".xml"):
			all = append(all, p)
		}
		return nil
	}
	// What can't be read of the folder comes to walk, where it is a remark.
	if err := fs.WalkDir(root.FS(), ".", walk); err != nil {
		r.remark(".", "the folder can't be read")
	}
	slices.Sort(all)
	return all
}

// read takes one report of at most limit bytes. What isn't a regular file is passed over in silence.
func (r *Results) read(root *os.Root, p string, limit int64) {
	info, err := lstat(root, p)
	switch {
	case err != nil:
		r.remark(p, "can't be read")
		return
	case !info.Mode().IsRegular(): // a link or a pipe that took the place of the file
		return
	case info.Size() > limit:
		r.remark(p, fmt.Sprintf("%d bytes, more than %d", info.Size(), limit))
		return
	}
	f, err := open(root, p, info)
	if err != nil {
		r.remark(p, "can't be read")
		return
	}
	defer f.Close()
	// The limit again: the size that lstat gave can be a lie.
	r.decode(io.LimitReader(f, limit), p)
}

// decode reads one report as a stream, so that a large one isn't in memory as a whole.
func (r *Results) decode(f io.Reader, p string) {
	d := xml.NewDecoder(f)
	d.CharsetReader = charset
	w := reading{r: r, file: p}
	defer w.cut()
	for {
		tok, err := d.Token()
		if err != nil {
			// What was read before counts. The remark says no more than that the
			// report is broken: what the decoder complains of quotes out of it.
			switch {
			case errors.Is(err, io.EOF): // read to its end, so nothing to say
			case errors.Is(err, errCharset):
				r.remark(p, errCharset.Error())
			default:
				r.remark(p, "the XML is broken")
			}
			return
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if !w.start(t) {
				return
			}
		case xml.EndElement:
			w.end(t)
		case xml.CharData:
			w.text(t)
		}
	}
}

// reading is what is known of a report while it is read.
type reading struct {
	r     *Results
	file  string
	depth int
	suite []string  // the name of every suite around, the innermost last
	tc    *testcase // the testcase being read, nil outside one
	in    *failure  // the failure or error being read, nil outside one
}

// start takes an element that begins; false ends the file.
func (w *reading) start(t xml.StartElement) bool {
	if w.depth++; w.depth > maxNesting {
		w.r.remark(w.file, fmt.Sprintf("an element of more than %d levels", maxNesting))
		return false
	}
	name := t.Name.Local
	if w.depth == 1 && name != "testsuites" && name != "testsuite" {
		return false // no report at all, so not a word about it
	}
	switch {
	case w.tc != nil:
		// Only what the testcase itself holds says whether it passed: a failure in a
		// rerunFailure or a flakyFailure is of a run that was tried again and ended.
		if w.depth == w.tc.depth+1 {
			switch name {
			case "failure", "error":
				w.in = &failure{depth: w.depth, message: attr(t, "message"), typ: attr(t, "type")}
			case "skipped":
				w.tc.skipped = true
			}
		}
	case name == "testsuite":
		w.suite = append(w.suite, attr(t, "name"))
	case name == "testcase":
		w.tc = &testcase{depth: w.depth, suite: attr(t, "classname"), name: attr(t, "name")}
		if w.tc.suite == "" && len(w.suite) > 0 {
			w.tc.suite = w.suite[len(w.suite)-1]
		}
	}
	return true
}

// end takes an element that ends.
func (w *reading) end(t xml.EndElement) {
	switch {
	case w.tc != nil && w.depth == w.tc.depth:
		w.r.count(w.tc, w.file)
		w.tc, w.in = nil, nil
	case w.in != nil && w.depth == w.in.depth:
		w.tc.add(w.in)
		w.in = nil
	case w.tc == nil && t.Name.Local == "testsuite" && len(w.suite) > 0:
		w.suite = w.suite[:len(w.suite)-1]
	}
	w.depth--
}

// cut takes the testcase that the file ended in, when it already holds a failure:
// nothing that follows could make it pass. Of another one nobody knows how it ended.
func (w *reading) cut() {
	if w.tc == nil {
		return
	}
	if w.in != nil {
		w.tc.add(w.in)
	}
	if w.tc.failed {
		w.r.count(w.tc, w.file)
	}
}

// text takes what stands between the elements of a failure.
func (w *reading) text(t xml.CharData) {
	if w.in == nil || len(w.in.text) >= maxText {
		return
	}
	w.in.text = append(w.in.text, t...)
	if len(w.in.text) > maxText {
		w.in.text = w.in.text[:maxText]
	}
}

// count takes a testcase whose outcome is known. One that failed isn't a skipped one,
// whatever else the report says about it.
func (r *Results) count(tc *testcase, file string) {
	r.Total++
	switch {
	case tc.failed:
		if len(r.Failed) < maxFailed {
			r.Failed = append(r.Failed, FailedTest{
				Suite: kube.OneLine(tc.suite, textSize), Name: kube.OneLine(tc.name, textSize),
				Why: tc.why, File: kube.OneLine(file, textSize),
			})
		} else {
			r.More++
		}
	case tc.skipped:
		r.Skipped++
	}
}

// testcase is what is being read of one test.
type testcase struct {
	depth   int    // how deep in the report its element stands
	suite   string // the classname it gives, else the suite around it
	name    string
	why     string // of the first failure or error in it
	failed  bool
	skipped bool
}

// add takes why a failure or an error says the test failed; the first has the
// say, and one of them is enough to make it fail.
func (tc *testcase) add(f *failure) {
	if !tc.failed {
		// Blank is as good as not there: the next one may say something.
		tc.failed, tc.why = true, cmp.Or(firstLine(f.message), firstLine(string(f.text)), firstLine(f.typ))
	}
}

// failure is a failure or an error element that is being read.
type failure struct {
	depth   int
	message string // the attribute of that name
	typ     string // the attribute of that name
	text    []byte // the beginning of the text of the element
}

// firstLine is the first line of a text with anything on it, made fit to show.
func firstLine(text string) string {
	for l := range strings.SplitSeq(text, "\n") {
		if l = kube.OneLine(l, textSize); l != "" {
			return l
		}
	}
	return ""
}

// attr is the value of an attribute of an element, "" when it has none.
func attr(t xml.StartElement, name string) string {
	for _, a := range t.Attr {
		if a.Name.Local == name && a.Name.Space == "" {
			return a.Value
		}
	}
	return ""
}

// remark says what couldn't be read of a file. Only its path comes from the
// folder, so a remark holds nothing of a report.
func (r *Results) remark(p, what string) {
	r.Remarks = append(r.Remarks, kube.OneLine(p, textSize)+": "+what)
}

// errCharset says that a report is in an encoding that isn't read here. Its
// name isn't in it: a remark holds nothing of a report.
var errCharset = errors.New("an encoding that isn't UTF-8, ISO-8859-1, windows-1252 or US-ASCII")

// charset reads a report that says which encoding it is in. Of those that aren't
// UTF-8, only the three that a test report comes in, and without a table:
// US-ASCII is a part of ISO-8859-1, and windows-1252 differs from it only in
// characters that no report needs.
func charset(name string, r io.Reader) (io.Reader, error) {
	switch strings.ToLower(name) {
	case "iso-8859-1", "windows-1252", "us-ascii":
		return &latin1{r}, nil
	}
	return nil, errCharset
}

// latin1 turns every byte into the character of that number.
type latin1 struct{ r io.Reader }

func (l *latin1) Read(p []byte) (int, error) {
	if len(p) < 2 {
		return 0, io.ErrShortBuffer
	}
	low := p[:len(p)/2] // every byte becomes at most two characters
	n, err := l.r.Read(low)
	out := n
	for _, b := range low[:n] {
		if b >= utf8.RuneSelf {
			out++
		}
	}
	// Back to front: what is written never stands where a byte still has to be read.
	for i, at := n-1, out-1; i >= 0; i-- {
		if b := low[i]; b < utf8.RuneSelf {
			p[at] = b
			at--
		} else {
			utf8.EncodeRune(p[at-1:at+1], rune(b))
			at -= 2
		}
	}
	return out, err
}
