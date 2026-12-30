package offload

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
)

// reportsIn is a folder with these files, and what Tests says of it.
func reportsIn(t *testing.T, files map[string]string) Results {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		write(t, dir, name, []byte(content), 0o644)
	}
	return Tests(open1(t, dir))
}

// said is what Results says, one line per fact and in order.
func said(r Results) string {
	all := []string{fmt.Sprintf("total %d, skipped %d, more %d", r.Total, r.Skipped, r.More)}
	for _, f := range r.Failed {
		all = append(all, fmt.Sprintf("\tfailed %q of %q in %q: %q", f.Name, f.Suite, f.File, f.Why))
	}
	all = append(all, r.Remarks...)
	return strings.Join(all, "\n")
}

// wants compares the whole of what Results says, and shows both.
func wants(t *testing.T, r Results, want ...string) {
	t.Helper()
	if got := said(r); got != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
}

// Catches: an error that is taken for a failure of its own, and a skipped test
// that is failed as well.
func TestAnErrorIsAFailureAndASkippedTestIsNot(t *testing.T) {
	wants(t, reportsIn(t, map[string]string{"r.xml": `<testsuite name="s">
		<testcase name="fine"/>
		<testcase name="bad"><failure message="boom"/></testcase>
		<testcase name="broke"><error message="blew up"/></testcase>
		<testcase name="gone"><skipped/></testcase>
		<testcase name="both"><skipped/><failure message="still"/></testcase>
	</testsuite>`}),
		"total 5, skipped 1, more 0",
		`	failed "bad" of "s" in "r.xml": "boom"`,
		`	failed "broke" of "s" in "r.xml": "blew up"`,
		`	failed "both" of "s" in "r.xml": "still"`,
	)
}

// Catches: the counts of a suite taken for what the tests are, instead of the
// testcases that were read.
func TestTheCountsOfASuiteHaveNoSay(t *testing.T) {
	wants(t, reportsIn(t, map[string]string{"r.xml": `<testsuites tests="99" failures="77" errors="66" skipped="55">
		<testsuite name="s" tests="7" failures="9" errors="9" skipped="3"/>
		<testsuite name="t" tests="4" failures="9" skipped="2"><testcase name="only"><failure message="x"/></testcase></testsuite>
	</testsuites>`}),
		"total 1, skipped 0, more 0",
		`	failed "only" of "t" in "r.xml": "x"`,
	)
}

// Catches: a testcase of a suite in a suite that is missed, or counted twice.
func TestATestOfANestedSuiteIsCountedOnce(t *testing.T) {
	wants(t, reportsIn(t, map[string]string{"r.xml": `<testsuites>
		<testsuite name="outer">
			<testcase name="a"/>
			<testsuite name="inner">
				<testcase name="b"><failure message="deep"/></testcase>
				<testsuite name="deepest">
					<testcase name="c" classname="its own"><failure message="own"/></testcase>
					<testcase name="d"/>
				</testsuite>
			</testsuite>
			<testcase name="e"><failure message="back"/></testcase>
		</testsuite>
	</testsuites>`}),
		"total 5, skipped 0, more 0",
		`	failed "b" of "inner" in "r.xml": "deep"`,
		`	failed "c" of "its own" in "r.xml": "own"`,
		`	failed "e" of "outer" in "r.xml": "back"`,
	)
}

// Catches: a test that was tried again and passed in the end, counted as failed
// because a run before it held a failure.
func TestAFlakyTestThatPassedInTheEndIsNotAFailure(t *testing.T) {
	wants(t, reportsIn(t, map[string]string{"r.xml": `<testsuite name="s">
		<testcase name="flaky">
			<rerunFailure message="first try"><failure message="nope">a stack</failure></rerunFailure>
			<flakyFailure><error message="second"/></flakyFailure>
			<rerunError message="third"/>
			<flakyError/>
		</testcase>
		<testcase name="late"><rerunFailure message="x"/><failure message="yes"/></testcase>
	</testsuite>`}),
		"total 2, skipped 0, more 0",
		`	failed "late" of "s" in "r.xml": "yes"`,
	)
}

// Catches: why a test failed taken from the wrong part of the failure, and text
// that comes through longer than it may.
func TestWhySaysWhy(t *testing.T) {
	for _, c := range []struct{ name, body, why string }{
		{"the attribute", `<failure message="the message"/>`, "the message"},
		{"an empty attribute and text", `<failure message="">it says here</failure>`, "it says here"},
		{"a blank attribute and text", `<failure message=" " type="T">real reason</failure>`, "real reason"},
		{"an attribute of a newline and text", `<failure message="&#10;" type="T">real reason</failure>`, "real reason"},
		{"an attribute and a line of control characters alone", "<failure message=\"&#127;\">&#133;&#127;\nreal reason</failure>", "real reason"},
		{"a blank attribute, no text, the type", `<failure message=" " type="T"/>`, "T"},
		{"an attribute of many lines", `<failure message="&#10;assert 1 == 2&#10; + where 1 = f()"/>`, "assert 1 == 2"},
		{"no attribute", `<failure>plain</failure>`, "plain"},
		{"the type alone", `<failure type="java.lang.AssertionError"/>`, "java.lang.AssertionError"},
		{"an empty attribute, no text, the type", `<failure message="" type="T"/>`, "T"},
		{"the message before the text and the type", `<failure message="m" type="T">text</failure>`, "m"},
		{"the first line of many", "<failure>\n \n\tfirst\nsecond\n</failure>", "first"},
		{"an escaped newline", `<failure>before&#10;after</failure>`, "before"},
		{"an escaped character", `<failure>&lt;be&amp;fo&gt;</failure>`, "<be&fo>"},
		{"a tab between words", "<failure>\tbefore\tafter\t</failure>", "before after"},
		{"10,000 characters", `<failure message="` + strings.Repeat("x", 10_000) + `"/>`, strings.Repeat("x", 197) + "…"},
		{"a hundred quotes", `<failure message="` + strings.Repeat("&quot;", 100) + `"/>`, strings.Repeat(`"`, 100)},
		{"the text of an error", `<error type="E">stack&#10;line</error>`, "stack"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := reportsIn(t, map[string]string{"r.xml": `<testsuite name="s"><testcase name="t">` + c.body + `</testcase></testsuite>`})
			wants(t, r, "total 1, skipped 0, more 0", fmt.Sprintf("\tfailed %q of %q in %q: %q", "t", "s", "r.xml", c.why))
			if len(r.Failed) != 1 {
				return
			}
			for _, s := range []string{r.Failed[0].Why, r.Failed[0].Name, r.Failed[0].Suite, r.Failed[0].File} {
				if len(s) > 200 || strings.IndexFunc(s, unicode.IsControl) >= 0 {
					t.Errorf("%q: %d bytes, control character at %d", s, len(s), strings.IndexFunc(s, unicode.IsControl))
				}
			}
		})
	}
}

// Catches: a control character of a name, a path or the text of a failure that
// comes through, so that a terminal would obey it.
func TestAControlCharacterNeverComesThrough(t *testing.T) {
	wants(t, reportsIn(t, map[string]string{"a\x1bb.xml": "<testsuite name=\"s\u0085e\">\n" +
		"\t<testcase name=\"n\ta&#10;b&#133;me\"><failure message=\"m\ts\u0085g\n\ton two lines\"/></testcase>\n" +
		"</testsuite>"}),
		"total 1, skipped 0, more 0",
		`	failed "n a b me" of "s e" in "ab.xml": "m s g"`,
	)
	// And what is no character at all ends the file, naming nothing of it.
	wants(t, reportsIn(t, map[string]string{"r\x1b.xml": "<testsuite name=\"s\"><testcase name=\"ho\x1bst\"/></testsuite>"}),
		"total 0, skipped 0, more 0",
		"r.xml: the XML is broken",
	)
}

// Catches: more failed tests than fit coming back, or the ones left out not
// being counted.
func TestTwentyFailedAndFiveMore(t *testing.T) {
	files := map[string]string{}
	for _, part := range []struct {
		file   string
		from   int
		howman int
	}{{"a.xml", 1, 15}, {"b.xml", 16, 10}} {
		var b strings.Builder
		b.WriteString(`<testsuite name="s">`)
		for n := part.from; n < part.from+part.howman; n++ {
			fmt.Fprintf(&b, `<testcase name="t%02d"><failure message="m%02d"/></testcase>`, n, n)
		}
		b.WriteString(`</testsuite>`)
		files[part.file] = b.String()
	}
	want := []string{"total 25, skipped 0, more 5"}
	for n := 1; n <= 20; n++ {
		file := "a.xml"
		if n > 15 {
			file = "b.xml"
		}
		want = append(want, fmt.Sprintf("\tfailed \"t%02d\" of \"s\" in %q: \"m%02d\"", n, file, n))
	}
	wants(t, reportsIn(t, files), want...)
}

// Catches: the first twenty in an order of chance instead of the order of the
// paths, and a file that isn't a report read for its name.
func TestTheOrderOfThePathsDecides(t *testing.T) {
	one := func(name string) string {
		return `<testsuite name="s"><testcase name="` + name + `"><failure message="x"/></testcase></testsuite>`
	}
	wants(t, reportsIn(t, map[string]string{
		"b.xml":   one("b"),
		"a.xml":   one("a"),
		"a/z.xml": one("a/z"),
		"c.txt":   one("c"),
	}),
		"total 3, skipped 0, more 0",
		`	failed "a" of "s" in "a.xml": "x"`,
		`	failed "a/z" of "s" in "a/z.xml": "x"`,
		`	failed "b" of "s" in "b.xml": "x"`,
	)
}

// Catches: everything of a report lost because it is broken halfway, and the
// files after it; and what stands in a report coming into a remark.
func TestAReportBrokenHalfwayKeepsWhatWasReadAndTheNextFile(t *testing.T) {
	wants(t, reportsIn(t, map[string]string{
		"a.xml": `<testsuite name="s"><testcase name="one"><failure message="kept"/></testcase>` +
			`<testcase name="two"><failure message="lost`,
		"b.xml": `<testsuite name="s"><testcase name="three"><error message="next"/></testcase></testsuite>`,
	}),
		"total 2, skipped 0, more 0",
		`	failed "one" of "s" in "a.xml": "kept"`,
		`	failed "three" of "s" in "b.xml": "next"`,
		`a.xml: the XML is broken`,
	)
}

// Catches: a failure lost because the file ends later in the same testcase, and
// a testcase without one counted although nobody knows how it ended.
func TestAFailureCountsWhenTheFileEndsInItsTestcase(t *testing.T) {
	const failed = "\tfailed \"t\" of \"s\" in \"a.xml\": \"x\""
	broken, deep := "a.xml: the XML is broken", "a.xml: an element of more than 3 levels"
	for _, c := range []struct {
		name, body string
		want       []string
	}{
		{"broken after the failure", "<failure message=\"x\"/><system-out>\x1b[31m</system-out>", []string{"total 2, skipped 0, more 0", failed, broken}},
		{"broken in the failure", "<failure message=\"x\">\x1b[31m</failure>", []string{"total 2, skipped 0, more 0", failed, broken}},
		{"too deep after the failure", `<failure message="x"/><properties><property><a/></property></properties>`, []string{"total 2, skipped 0, more 0", failed, deep}},
		{"broken without a failure", "<system-out>\x1b[31m</system-out>", []string{"total 1, skipped 0, more 0", broken}},
		{"broken after a skipped", "<skipped/><system-out>\x1b[31m</system-out>", []string{"total 1, skipped 0, more 0", broken}},
	} {
		t.Run(c.name, func(t *testing.T) {
			set(t, &maxNesting, 3)
			wants(t, reportsIn(t, map[string]string{
				"a.xml": `<testsuite name="s"><testcase name="t">` + c.body + `</testcase></testsuite>`,
				"b.xml": `<testsuite name="s"><testcase name="next"/></testsuite>`,
			}), c.want...)
		})
	}
}

// Catches: a link x.xml to a file outside the folder that is read, and a folder
// that is a link walked into.
func TestALinkIsNeverFollowed(t *testing.T) {
	outside := t.TempDir()
	write(t, outside, "secret.xml", []byte(`<testsuite name="out"><testcase name="there"><failure message="read"/></testcase></testsuite>`), 0o644)
	write(t, outside, "in/also.xml", []byte(`<testsuite name="out"><testcase name="also"><failure message="read"/></testcase></testsuite>`), 0o644)
	dir := t.TempDir()
	write(t, dir, "good.xml", []byte(`<testsuite name="s"><testcase name="here"><failure message="kept"/></testcase></testsuite>`), 0o644)
	symlink(t, dir, "x.xml", filepath.Join(outside, "secret.xml"))
	symlink(t, dir, "near.xml", "good.xml")
	symlink(t, dir, "folder", outside)
	wants(t, Tests(open1(t, dir)),
		"total 1, skipped 0, more 0",
		`	failed "here" of "s" in "good.xml": "kept"`,
	)
}

// Catches: a file above the limit, more files than the limit, and elements
// nested deeper than the limit, each ending what it is in instead of all.
func TestTheLimitsOfWhatIsRead(t *testing.T) {
	one := func(name string) string {
		return `<testsuite name="s"><testcase name="` + name + `"><failure message="x"/></testcase></testsuite>`
	}
	t.Run("a file above the limit", func(t *testing.T) {
		set(t, &maxReportSize, 200)
		big := one("big") + strings.Repeat("<!-- a comment -->", 30)
		wants(t, reportsIn(t, map[string]string{
			"big.xml": big,
			"ok.xml":  one("ok"),
		}),
			"total 1, skipped 0, more 0",
			`	failed "ok" of "s" in "ok.xml": "x"`,
			fmt.Sprintf("big.xml: %d bytes, more than 200", len(big)),
		)
	})
	t.Run("more files than the limit", func(t *testing.T) {
		set(t, &maxReports, 2)
		wants(t, reportsIn(t, map[string]string{
			"a.xml": one("a"), "b.xml": one("b"), "c.xml": one("c"), "d.xml": one("d"),
		}),
			"total 2, skipped 0, more 0",
			`	failed "a" of "s" in "a.xml": "x"`,
			`	failed "b" of "s" in "b.xml": "x"`,
			`c.xml: more than 2 *.xml files, so this one and what follows isn't read`,
		)
	})
	t.Run("more remarks than the limit", func(t *testing.T) {
		set(t, &maxRemarks, 1)
		wants(t, reportsIn(t, map[string]string{
			"a.xml": "<testsuite>", "b.xml": "<testsuite>", "c.xml": "<testsuite>", "d.xml": one("d"),
		}),
			"total 1, skipped 0, more 0",
			`	failed "d" of "s" in "d.xml": "x"`,
			`a.xml: the XML is broken`,
			`2 remarks more`,
		)
	})
	t.Run("nested too deep", func(t *testing.T) {
		set(t, &maxNesting, 3)
		wants(t, reportsIn(t, map[string]string{
			"a.xml": `<testsuites><testcase name="kept"><failure message="k"/></testcase>` +
				`<testsuite name="a"><testsuite name="b"><testcase name="deep"/></testsuite></testsuite></testsuites>`,
			"b.xml": one("b"),
		}),
			"total 2, skipped 0, more 0",
			`	failed "kept" of "" in "a.xml": "k"`,
			`	failed "b" of "s" in "b.xml": "x"`,
			`a.xml: an element of more than 3 levels`,
		)
	})
}

// Catches: a report in an encoding that isn't UTF-8 that isn't read, and one in
// an unknown encoding that is read as if it were.
func TestAnEncodingThatIsNotUTF8(t *testing.T) {
	for _, name := range []string{"ISO-8859-1", "windows-1252", "us-ascii"} {
		t.Run(name, func(t *testing.T) {
			body := `<?xml version="1.0" encoding="` + name + `"?><testsuite name="s">` +
				`<testcase name="caf` + "\xe9" + `"><failure message="` + "\xe9" + `tat"/></testcase></testsuite>`
			wants(t, reportsIn(t, map[string]string{"r.xml": body}),
				"total 1, skipped 0, more 0",
				`	failed "café" of "s" in "r.xml": "état"`,
			)
		})
	}
	t.Run("an unknown encoding", func(t *testing.T) {
		body := `<?xml version="1.0" encoding="BIG-5"?><testsuite name="s">` +
			`<testcase name="caf` + "\xe9" + `"><failure message="` + "\xe9" + `tat"/></testcase></testsuite>`
		wants(t, reportsIn(t, map[string]string{"r.xml": body}),
			"total 0, skipped 0, more 0",
			`r.xml: an encoding that isn't UTF-8, ISO-8859-1, windows-1252 or US-ASCII`,
		)
	})
}

// Catches: a DOCTYPE with an external entity that the decoder reads, so that a
// file that the report names comes into the results.
func TestAnEntityThatNamesAFileGivesNothingOfIt(t *testing.T) {
	const secret = "the words of the file that the entity names"
	outside := t.TempDir()
	write(t, outside, "secret.txt", []byte(secret), 0o644)
	for name, target := range map[string]string{
		"near.xml": "secret.txt",
		"far.xml":  filepath.Join(outside, "secret.txt"),
	} {
		report := `<!DOCTYPE testsuite [<!ENTITY e SYSTEM "` + target + `">]><testsuite name="s">` +
			`<testcase name="&e;"><failure message="&e;"/></testcase></testsuite>`
		r := reportsIn(t, map[string]string{name: report, "secret.txt": secret})
		wants(t, r, "total 0, skipped 0, more 0", name+": the XML is broken")
		if all := said(r); strings.Contains(all, secret) {
			t.Errorf("%s: a report says %q", name, secret)
		}
	}
}

// Catches: a pom.xml or an HTML page that gives a remark, a testsuite that is
// only part of another document that is counted, and a file with no element at
// all that gets a remark.
func TestAReportThatIsNotOneIsPassedOverInSilence(t *testing.T) {
	wants(t, reportsIn(t, map[string]string{
		"pom.xml":   `<project><modelVersion>4.0.0</modelVersion><name>a project</name></project>`,
		"fake.xml":  `<project><testsuite name="s"><testcase name="in a pom"><failure message="x"/></testcase></testsuite></project>`,
		"page.xml":  `<!DOCTYPE html><html><body><p>an HTML page</p><br/></body></html>`,
		"empty.xml": ``,
		"junk.xml":  `not XML at all, and so no element at all`,
	}),
		"total 0, skipped 0, more 0",
	)
}

// Catches: a report or a folder that can't be read, passed over without a word.
func TestWhatCannotBeReadIsARemark(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "shut"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.xml", "b.xml", "shut/c.xml"} {
		write(t, dir, name, []byte(`<testsuite name="s"><testcase name="t"/></testsuite>`), 0o644)
	}
	for name, back := range map[string]os.FileMode{"a.xml": 0o600, "shut": 0o700} {
		if err := os.Chmod(filepath.Join(dir, name), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, name), back) })
	}
	wants(t, Tests(open1(t, dir)),
		"total 1, skipped 0, more 0",
		"shut: the folder can't be read",
		"a.xml: can't be read",
	)
}
