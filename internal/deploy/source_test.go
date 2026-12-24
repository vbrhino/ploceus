package deploy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Catches: an input of a build that is forgotten, so a change in it ships the old image.
func TestEveryInputOfABuildCounts(t *testing.T) {
	must := func(err error) {
		if err != nil {
			t.Helper()
			t.Fatal(err)
		}
	}
	type project struct {
		dir string
		b   buildSpec
		how []string
	}
	write := func(p *project, name, text string) {
		must(os.WriteFile(filepath.Join(p.dir, name), []byte(text), 0o644))
	}
	create := func() *project {
		p := &project{t.TempDir(), buildSpec{context: ".", dockerfile: "Dockerfile"}, []string{"target", "A=1"}}
		must(os.MkdirAll(filepath.Join(p.dir, "src"), 0o755))
		must(os.MkdirAll(filepath.Join(p.dir, "target"), 0o755))
		write(p, "Dockerfile", "FROM scratch\nCOPY . .\n")
		write(p, ".dockerignore", "# made here\n.dockerignore\n/target/\n*.log\n")
		write(p, "src/a", "one")
		write(p, "target/out", "one")
		write(p, "x.log", "one")
		must(os.Symlink("src/a", filepath.Join(p.dir, "link")))
		return p
	}
	sum := func(p *project) string {
		s, err := fingerprint(tree{dir: p.dir}, p.b, p.how)
		must(err)
		return s
	}
	first := sum(create())
	for name, c := range map[string]struct {
		change func(p *project)
		same   bool
	}{
		"nothing, in another folder": {func(*project) {}, true},
		"written again": {func(p *project) {
			write(p, "src/a", "one")
			must(os.Chtimes(filepath.Join(p.dir, "src/a"), time.Unix(1, 0), time.Unix(1, 0)))
		}, true},
		"ignored by name": {func(p *project) { write(p, "target/out", "two") }, true},
		"ignored pattern": {func(p *project) { write(p, "x.log", "two") }, false},
		"content":         {func(p *project) { write(p, "src/a", "two") }, false},
		"new file":        {func(p *project) { write(p, "src/b", "") }, false},
		"renamed":         {func(p *project) { must(os.Rename(filepath.Join(p.dir, "src/a"), filepath.Join(p.dir, "src/b"))) }, false},
		"mode":            {func(p *project) { must(os.Chmod(filepath.Join(p.dir, "src/a"), 0o755)) }, false},
		"link": {func(p *project) {
			must(os.Remove(filepath.Join(p.dir, "link")))
			must(os.Symlink("src", filepath.Join(p.dir, "link")))
		}, false},
		"Dockerfile":      {func(p *project) { write(p, "Dockerfile", "FROM scratch\nCOPY src .\n") }, false},
		"what is ignored": {func(p *project) { write(p, ".dockerignore", ".dockerignore\n/target/\n") }, false},
	} {
		p := create()
		c.change(p)
		if got := sum(p) == first; got != c.same {
			t.Errorf("%s: same %t", name, got)
		}
	}
	p := create()
	write(p, ".dockerignore", "target\n!target/out\n")
	before := sum(p)
	write(p, "target/out", "two")
	if sum(p) == before {
		t.Error("a file that .dockerignore takes back is left out")
	}
	p = create()
	write(p, "sub.Dockerfile", "FROM scratch\n")
	write(p, "sub.Dockerfile.dockerignore", "x.log\n")
	p.b.dockerfile = "sub.Dockerfile"
	before = sum(p)
	write(p, "target/out", "two")
	if sum(p) == before {
		t.Error("the .dockerignore of another Dockerfile is used")
	}
	write(p, "sub.Dockerfile", "FROM scratch\nadd --checksum=x https://example.com/x /\n")
	if _, err := fingerprint(tree{dir: p.dir}, p.b, p.how); err == nil {
		t.Error("ADD may fetch something else today")
	}
	p = create()
	must(os.Truncate(filepath.Join(p.dir, "src/a"), maxSourceBytes))
	if _, err := fingerprint(tree{dir: p.dir}, p.b, p.how); err == nil {
		t.Error("a very large folder is read")
	}
}

// Catches: an image that is reused although it is old, or a record that points elsewhere.
func TestReuseOnlyWhenSure(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	digest := "sha256:" + strings.Repeat("a", 64)
	for name, c := range map[string]struct {
		last kube.Build
		want bool
	}{
		"same":           {kube.Build{Source: "s", Digest: digest, At: at(-time.Hour)}, true},
		"other source":   {kube.Build{Source: "x", Digest: digest, At: at(-time.Hour)}, false},
		"a day old":      {kube.Build{Source: "s", Digest: digest, At: at(-24 * time.Hour)}, false},
		"in the future":  {kube.Build{Source: "s", Digest: digest, At: at(time.Hour)}, false},
		"no digest":      {kube.Build{Source: "s", Digest: "sha256:x@other/image", At: at(-time.Hour)}, false},
		"never recorded": {kube.Build{}, false},
	} {
		if got := reusable(c.last, "s", now); got != c.want {
			t.Errorf("%s: %t", name, got)
		}
	}
	if reusable(kube.Build{Digest: digest, At: at(0)}, "", now) {
		t.Error("a source that can't be compared counts as the same")
	}
}
