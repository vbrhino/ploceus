package deploy

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/runs"
	goyaml "go.yaml.in/yaml/v2"
	"sigs.k8s.io/yaml"
)

var imageName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

type manifest struct {
	dir         string
	src         tree
	name        string
	build       map[string]buildSpec
	deploy      []string
	deployNames []string
	text        string
	infra       *kube.Needs // nil when the repo says nothing about infra
	dev         map[string]map[string]any
	exec        Exec
	execIssues  []string
	issues      []string
}

// Exec is the exec section: the settings of builds and tests in the cluster.
type Exec struct {
	Image, Memory, CPU string
	Timeout            time.Duration
	Reports            []string // patterns, relative to the root of the repository
	Cache              []string // folders of the run that stay for the next one, written out in full
	CacheSize          string   // of the volume of the repository when it is made
}

type buildSpec struct {
	context, dockerfile, target string
	args                        []string
}

func load(dir string) (*manifest, error) {
	if dir == "" {
		return nil, errors.New("missing project directory")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	return read(tree{dir: dir}, filepath.Base(dir))
}

// loadInside is load for a pod: nothing outside dir is read, now or later through what it returns. Its src.root is open.
// The repository goes by its name in the catalog, as records and the lock go by name: one that calls itself otherwise is
// refused.
func loadInside(dir, name string) (*manifest, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	m, err := read(tree{dir: dir, root: root}, name)
	if err == nil && m.name != name {
		err = fmt.Errorf("ploceus.yaml calls itself %s, the catalog says %s: leave name out of it, or make it %s", m.name, name, name)
	}
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	return m, nil
}

func read(src tree, fallback string) (*manifest, error) {
	raw, err := src.read("ploceus.yaml")
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no ploceus.yaml in %s", filepath.Base(src.dir))
	}
	if err != nil {
		return nil, err
	}
	return parseManifest(src, fallback, raw)
}

func parseManifest(src tree, fallback string, raw []byte) (*manifest, error) {
	dir := src.dir
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("ploceus.yaml: %w", err)
	}
	m := &manifest{dir: dir, src: src, name: fallback, build: map[string]buildSpec{}, dev: map[string]map[string]any{}}
	if s, ok := text(doc["name"]); ok {
		// The name as written: what YAML makes of 1.10 or of a date in digits would name another repository.
		var written struct{ Name string }
		if _, is := doc["name"].(string); !is && goyaml.Unmarshal(raw, &written) == nil {
			s = written.Name
		}
		m.name = s
		m.checkName("name", s)
	} else if doc["name"] != nil {
		m.issue("name takes the name of the repository")
	}
	m.text = string(raw)
	for key, value := range doc {
		switch key {
		case "name":
		case "infra":
			m.parseInfra(value)
		case "build":
			m.parseBuild(value)
		case "deploy":
			m.parseDeploy(value)
		case "dev":
			m.parseDev(value)
		case "exec":
			m.parseExec(value)
		default:
			m.issue("section %q is not supported", key)
		}
	}
	sort.Strings(m.issues)
	sort.Strings(m.execIssues)
	return m, nil
}

func (m *manifest) issue(format string, args ...any) {
	m.issues = append(m.issues, fmt.Sprintf(format, args...))
}

// text is what stands where the file says text. What YAML makes a number or a yes is taken as YAML reads it: a target
// of 1 is the target "1". Only a list or a map is no text.
func text(v any) (string, bool) {
	switch v := v.(type) {
	case nil:
		return "", false
	case string:
		return v, true
	case []any, map[string]any:
		return "", false
	}
	return fmt.Sprint(v), true
}

// wantText gives the text at a place, and says what is wrong when a list or a map stands there. Nothing at all is no
// issue: what isn't there means what is so by default.
func (m *manifest) wantText(where string, v any) (string, bool) {
	if v == nil {
		return "", false
	}
	s, ok := text(v)
	if !ok {
		m.issue("%s takes text", where)
	}
	return s, ok
}

// wantNames gives the names of a list. What YAML makes a number or a yes is a name as text, as elsewhere where text
// goes; only a list or a map in the list is no name, and then the whole list is refused.
func (m *manifest) wantNames(where string, v any) ([]string, bool) {
	if v == nil {
		return nil, false
	}
	items := list(v)
	if items == nil {
		m.issue("%s takes a list of names", where)
		return nil, false
	}
	names := make([]string, 0, len(items))
	for _, item := range items {
		s, ok := text(item)
		if !ok {
			m.issue("%s takes a list of names", where)
			return nil, false
		}
		names = append(names, s)
	}
	return names, true
}

func isList(v any) bool { _, ok := v.([]any); return ok }
func isMap(v any) bool  { _, ok := v.(map[string]any); return ok }

// parseInfra looks at the section before it turns it into what a deploy needs: an issue then names a key of the file,
// not what the reader of YAML made of it. The strict reading of the section stays behind the looking: needs must be
// there, own may only name what needs names, and the version must be a version.
func (m *manifest) parseInfra(value any) {
	// The file says something about infra even where what stands there is wrong: the catalog and a deploy tell a
	// broken section from no section at all.
	m.infra = &kube.Needs{}
	if value != nil && !isMap(value) {
		m.issue("infra takes a map with needs")
		return
	}
	before := len(m.issues)
	for key, v := range object(value) {
		switch key {
		case "version":
			if s, ok := m.wantText("infra.version", v); ok {
				m.infra.Version = s
			}
		case "needs", "own":
			to := &m.infra.Needs
			if key == "own" {
				to = &m.infra.Own
			}
			if names, ok := m.wantNames("infra."+key, v); ok {
				*to = names
			}
		default:
			m.issue("infra.%s is not supported", key)
		}
	}
	if len(m.issues) > before {
		return // the looking said what is wrong; the strict reading would only say it worse
	}
	switch {
	case m.infra.Needs == nil:
		m.issue("infra has no needs; use needs: [] to drop everything")
	case slices.ContainsFunc(m.infra.Own, func(name string) bool { return !slices.Contains(m.infra.Needs, name) }):
		m.issue("infra.own may only name components that are also in needs")
	case !versionOK(m.infra.Version):
		m.issue("invalid infra version %q; give one such as 1.4.0, or leave it out for the newest", m.infra.Version)
	}
}

func (m *manifest) parseBuild(value any) {
	if value == nil {
		return
	}
	if !isMap(value) {
		m.issue("build takes a map of images")
		return
	}
	for name, spec := range object(value) {
		b := buildSpec{context: ".", dockerfile: "Dockerfile"}
		switch {
		case spec == nil: // nothing behind the name: what is so by default
		case isMap(spec):
			m.parseImage(name, object(spec), &b)
		default:
			if s, ok := text(spec); ok {
				b.context = s
			} else {
				m.issue("build.%s takes a folder or a map", name)
			}
		}
		m.checkName("build", name)
		m.build[name] = b
	}
}

func (m *manifest) parseImage(name string, spec map[string]any, b *buildSpec) {
	for key, v := range spec {
		switch key {
		case "context":
			if s, ok := m.wantText("build."+name+".context", v); ok {
				b.context = s
			}
		case "dockerfile":
			if s, ok := m.wantText("build."+name+".dockerfile", v); ok {
				b.dockerfile = s
			}
		case "target":
			if s, ok := m.wantText("build."+name+".target", v); ok {
				b.target = s
			}
		case "args":
			m.parseArgs(name, v, b)
		default:
			m.issue("build.%s.%s is not supported", name, key)
		}
	}
}

func (m *manifest) parseArgs(name string, v any, b *buildSpec) {
	switch {
	case v == nil:
	case isMap(v):
		for k, a := range object(v) {
			if s, ok := m.wantText("build."+name+".args."+k, a); ok {
				b.args = append(b.args, k+"="+s)
			}
		}
	case isList(v):
		for n, a := range list(v) {
			if s, ok := m.wantText(fmt.Sprintf("build.%s.args entry %d", name, n+1), a); ok {
				b.args = append(b.args, s)
			}
		}
	default:
		m.issue("build.%s.args takes a list or a map", name)
		return
	}
	sort.Strings(b.args)
	m.checkArgNames(name, b.args)
}

func (m *manifest) parseDev(value any) {
	if value == nil {
		return
	}
	if !isMap(value) {
		m.issue("dev takes a map of names")
		return
	}
	for name, spec := range object(value) {
		if spec != nil && !isMap(spec) {
			m.issue("dev.%s takes a map", name)
			continue
		}
		m.dev[name] = object(spec)
	}
}

func (m *manifest) parseExec(value any) {
	before := len(m.issues)
	defer func() { m.execIssues = append(m.execIssues, m.issues[before:]...) }()
	if value == nil {
		return
	}
	if !isMap(value) {
		m.issue("exec takes a map")
		return
	}
	hasTimeout := false
	for key, v := range object(value) {
		switch key {
		case "image":
			if v == nil {
				m.issue("exec.image takes the name of an image")
				continue
			}
			s, ok := m.wantText("exec.image", v)
			if !ok {
				continue
			}
			if s == "" || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
				m.issue("exec.image takes the name of an image")
				continue
			}
			m.exec.Image = s
		case "memory":
			if s, ok := m.wantText("exec.memory", v); ok {
				m.exec.Memory = s
			}
		case "cpu":
			if s, ok := m.wantText("exec.cpu", v); ok {
				m.exec.CPU = s
			}
		case "timeout":
			if v == nil {
				continue
			}
			s, ok := text(v)
			if !ok {
				m.issue("exec.timeout takes a time such as 30m or 1h")
				continue
			}
			d, err := time.ParseDuration(s)
			if err != nil {
				m.issue("exec.timeout takes a time such as 30m or 1h")
				continue
			}
			hasTimeout, m.exec.Timeout = true, d
		case "reports":
			m.parseExecReports(v)
		case "cache":
			m.parseExecCache(v)
		case "cacheSize":
			if s, ok := m.wantText("exec.cacheSize", v); ok {
				m.exec.CacheSize = s
			}
		default:
			m.issue("exec.%s is not supported", key)
		}
	}
	if err := runs.MemoryLimit(m.exec.Memory); err != nil {
		m.issue("exec: %v", err)
	}
	if err := runs.CacheSize(m.exec.CacheSize); err != nil {
		m.issue("exec.cacheSize: %v", err)
	}
	if err := runs.CPULimit(m.exec.CPU); err != nil {
		m.issue("exec: %v", err)
	}
	if hasTimeout {
		if err := runs.TimeoutLimit(m.exec.Timeout); err != nil {
			m.issue("exec: %v", err)
		}
	}
}

func (m *manifest) parseExecReports(v any) {
	if v == nil {
		return
	}
	if !isList(v) {
		m.issue("exec.reports takes a list of patterns")
		return
	}
	for _, item := range list(v) {
		if s, ok := m.wantText("exec.reports", item); ok {
			m.exec.Reports = append(m.exec.Reports, s)
		}
	}
	if err := runs.Reports(m.exec.Reports); err != nil {
		m.issue("exec.reports: %v", err)
	}
}

func (m *manifest) parseExecCache(v any) {
	if v == nil {
		return
	}
	if !isList(v) {
		m.issue("exec.cache takes a list of folders")
		return
	}
	for _, item := range list(v) {
		if s, ok := m.wantText("exec.cache", item); ok {
			m.exec.Cache = append(m.exec.Cache, s)
		}
	}
	if err := runs.Cache(m.exec.Cache); err != nil {
		m.issue("exec.cache: %v", err)
	}
}

// checkName refuses what could say more than a name: those of the repository and of a build stand in the line that tells
// the builder where to push, and a comma there starts another setting.
func (m *manifest) checkName(of, name string) {
	if !imageName.MatchString(name) {
		m.issue("%s: %q can't be a name: only letters, digits, '.', '_' and '-'", of, name)
	}
}

// checkArgNames refuses what would tell the builder how to build, such as which cache folders to use. A name with a
// variable could become one of those after it is filled in.
func (m *manifest) checkArgNames(build string, args []string) {
	for _, a := range args {
		if name, _, _ := strings.Cut(a, "="); strings.HasPrefix(name, "BUILDKIT_") || strings.Contains(name, "$") || name == loginEnv { // buildx would fill in the login
			m.issue("build.%s.args: %s can't be set: a name can't be DOCKER_AUTH_CONFIG, start with BUILDKIT_ or hold a variable", build, name)
		}
	}
}

func (m *manifest) parseDeploy(value any) {
	var commands []any
	switch section := value.(type) {
	case nil:
		return
	case []any:
		commands = section
	case map[string]any:
		for key, v := range section {
			if key != "commands" {
				m.issue("deploy.%s is not supported", key)
				continue
			}
			switch {
			case v == nil:
			case isList(v):
				commands = list(v)
			default:
				m.issue("deploy.commands takes a list of commands")
			}
		}
	default:
		m.issue("deploy takes a list of commands")
		return
	}
	for n, c := range commands {
		m.parseCommand(n+1, c)
	}
}

// parseCommand reads the n-th command of the section: a line of the shell, or a map with that line and a name to show.
// A number or a yes is no command: yes would run as true, and the deploy would succeed without doing anything.
func (m *manifest) parseCommand(n int, c any) {
	where := fmt.Sprintf("deploy command %d", n)
	var line, name string
	if s, ok := c.(string); ok {
		line = s
	} else if spec := object(c); spec != nil {
		command, ok := spec["command"].(string)
		if !ok {
			m.issue("%s takes text or a map with command", where)
			return
		}
		line = command
		name, _ = m.wantText(where+" name", spec["name"])
		for key := range spec {
			if key != "command" && key != "name" {
				m.issue("%s: %s is not supported", where, key)
			}
		}
	} else {
		m.issue("%s takes text or a map with command", where)
		return
	}
	if name == "" {
		name = strings.SplitN(line, "\n", 2)[0]
	}
	m.deploy, m.deployNames = append(m.deploy, line), append(m.deployNames, name)
}

// noDeploy is the reason of a ploceus.yaml that has no commands to run.
const noDeploy = "ploceus.yaml has no deploy section"

// cantDeploy is why nothing of this repository can be deployed: what is wrong with ploceus.yaml, and when nothing is,
// that it has no deploy section. ploceus check, the catalog and MCP all answer with this.
func (m *manifest) cantDeploy() []string {
	switch {
	case len(m.issues) > 0:
		return m.issues
	case len(m.deploy) == 0:
		return []string{noDeploy}
	}
	return nil
}

// ExecOf reads the exec section of the ploceus.yaml in dir. No file gives an empty Exec; issues of other sections
// don't matter.
func ExecOf(dir string) (Exec, error) {
	if dir == "" {
		return Exec{}, errors.New("missing project directory")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return Exec{}, err
	}
	src := tree{dir: dir}
	raw, err := src.read("ploceus.yaml")
	if errors.Is(err, os.ErrNotExist) {
		return Exec{}, nil
	}
	if err != nil {
		return Exec{}, err
	}
	m, err := parseManifest(src, filepath.Base(dir), raw)
	if err != nil {
		return Exec{}, err
	}
	if len(m.execIssues) > 0 {
		return Exec{}, fmt.Errorf("ploceus.yaml: %s", strings.Join(m.execIssues, "; "))
	}
	return m.exec, nil
}

// Issues says why the ploceus.yaml in dir can't be deployed; nothing means that it can.
func Issues(dir string) ([]string, error) {
	m, err := load(dir)
	if err != nil {
		return nil, err
	}
	return m.cantDeploy(), nil
}

// Name is the name of the repository in dir: the name in its ploceus.yaml, else the name of the folder.
// What else that file says doesn't matter here.
func Name(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	if m, err := load(abs); err == nil {
		return m.name
	}
	return filepath.Base(abs)
}

// Description is what the catalog shows of a folder.
type Description struct {
	Needs   []string // nil when the repo says nothing about infra
	Version string
	Problem string // why it can't be deployed
	Sources string // the deploy commands and the Dockerfiles, which name the images that are pulled
}

// Describe reads the ploceus.yaml in dir and what it builds.
func Describe(dir string) (d Description) {
	m, err := load(dir)
	if err != nil {
		d.Problem = err.Error()
		return d
	}
	if m.infra != nil {
		d.Needs, d.Version = m.infra.Needs, m.infra.Version
	}
	if why := m.cantDeploy(); len(why) > 0 {
		d.Problem = why[0]
		if d.Problem != noDeploy { // the place of the problem is already in the line of an issue
			d.Problem = "ploceus.yaml: " + d.Problem
		}
	}
	d.Sources = strings.Join(m.deploy, "\n")
	for _, b := range m.build {
		raw, _ := os.ReadFile(filepath.Join(dir, b.context, b.dockerfile))
		d.Sources += "\n" + string(raw)
	}
	return d
}

// Check looks at every folder and says what it found. It ends with an error when one of them can't be deployed, so
// that a pipeline that runs it goes red. Given no folder it prints nothing and says to name one.
func Check(out io.Writer, dirs []string) error {
	if len(dirs) == 0 {
		return errors.New("name a folder, such as: ploceus check .") //nolint:staticcheck // the words end with the command to type
	}
	ok := 0
	for _, dir := range dirs {
		m, err := load(dir)
		if err != nil {
			fmt.Fprintf(out, "ERROR %s: %v\n", dir, err)
			continue
		}
		why := m.cantDeploy()
		verdict := "OK   "
		if len(why) > 0 {
			verdict = "FIX  "
		} else {
			ok++
		}
		fmt.Fprintf(out, "%s %s (build %d, deploy %d, dev %d) %s\n", verdict, filepath.Base(m.dir),
			len(m.build), len(m.deploy), len(m.dev), strings.Join(why, "; "))
	}
	fmt.Fprintf(out, "%d of %d can be deployed\n", ok, len(dirs))
	if ok < len(dirs) {
		return fmt.Errorf("%d of %d can't be deployed", len(dirs)-ok, len(dirs))
	}
	return nil
}

func object(v any) map[string]any { o, _ := v.(map[string]any); return o }
func list(v any) []any            { l, _ := v.([]any); return l }
