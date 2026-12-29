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

	"github.com/vbrhino/ploceus/internal/kube"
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
	issues      []string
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
	dir := src.dir
	raw, err := src.read("ploceus.yaml")
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no ploceus.yaml in %s", filepath.Base(dir))
	}
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("ploceus.yaml: %w", err)
	}
	m := &manifest{dir: dir, src: src, name: fallback, build: map[string]buildSpec{}, dev: map[string]map[string]any{}}
	if s, ok := doc["name"].(string); ok {
		m.name = s
		m.checkName("name", s)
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
			for name, spec := range object(value) {
				m.dev[name] = object(spec)
			}
		default:
			m.issue("section %q is not supported", key)
		}
	}
	sort.Strings(m.issues)
	return m, nil
}

func (m *manifest) issue(format string, args ...any) {
	m.issues = append(m.issues, fmt.Sprintf(format, args...))
}

func (m *manifest) parseInfra(value any) {
	raw, err := yaml.Marshal(value)
	if err == nil {
		m.infra = &kube.Needs{}
		err = yaml.UnmarshalStrict(raw, m.infra)
	}
	switch {
	case err != nil:
		m.issue("infra: %v", err)
	case m.infra.Needs == nil:
		m.issue("infra has no needs; use needs: [] to drop everything")
	case slices.ContainsFunc(m.infra.Own, func(name string) bool { return !slices.Contains(m.infra.Needs, name) }):
		m.issue("infra.own may only name components that are also in needs")
	case !versionOK(m.infra.Version):
		m.issue("invalid infra version %q; give one such as 1.4.0, or leave it out for the newest", m.infra.Version)
	}
}

func (m *manifest) parseBuild(value any) {
	for name, spec := range object(value) {
		b := buildSpec{context: ".", dockerfile: "Dockerfile"}
		if s, ok := spec.(string); ok {
			b.context = s
		}
		for key, v := range object(spec) {
			switch key {
			case "context":
				b.context = fmt.Sprint(v)
			case "dockerfile":
				b.dockerfile = fmt.Sprint(v)
			case "target":
				b.target = fmt.Sprint(v)
			case "args":
				for k, a := range object(v) {
					b.args = append(b.args, fmt.Sprintf("%s=%v", k, a))
				}
				for _, a := range list(v) {
					b.args = append(b.args, fmt.Sprint(a))
				}
				sort.Strings(b.args)
				m.checkArgNames(name, b.args)
			default:
				m.issue("build.%s.%s is not supported", name, key)
			}
		}
		m.checkName("build", name)
		m.build[name] = b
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
	commands := list(value)
	for key, v := range object(value) {
		switch key {
		case "commands":
			commands = list(v)
		default:
			m.issue("deploy.%s is not supported", key)
		}
	}
	for _, c := range commands {
		line, ok := c.(string)
		if !ok {
			line, ok = object(c)["command"].(string)
		}
		if !ok {
			m.issue("deploy command %v is not supported", c)
			continue
		}
		name, ok := object(c)["name"].(string)
		if !ok {
			name = strings.SplitN(line, "\n", 2)[0]
		}
		m.deploy, m.deployNames = append(m.deploy, line), append(m.deployNames, name)
	}
}

// Issues says what is wrong with the ploceus.yaml in dir; nothing means that it can be deployed.
func Issues(dir string) ([]string, error) {
	m, err := load(dir)
	if err != nil {
		return nil, err
	}
	return m.issues, nil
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
	switch {
	case len(m.issues) > 0:
		d.Problem = "ploceus.yaml: " + m.issues[0]
	case len(m.deploy) == 0:
		d.Problem = "ploceus.yaml has no deploy section"
	}
	d.Sources = strings.Join(m.deploy, "\n")
	for _, b := range m.build {
		raw, _ := os.ReadFile(filepath.Join(dir, b.context, b.dockerfile))
		d.Sources += "\n" + string(raw)
	}
	return d
}

func Check(out io.Writer, dirs []string) error {
	ok := 0
	for _, dir := range dirs {
		m, err := load(dir)
		if err != nil {
			fmt.Fprintf(out, "ERROR %s: %v\n", dir, err)
			continue
		}
		verdict := "OK   "
		if len(m.issues) == 0 {
			ok++
		} else {
			verdict = "FIX  "
		}
		fmt.Fprintf(out, "%s %s (build %d, deploy %d, dev %d) %s\n", verdict, filepath.Base(m.dir),
			len(m.build), len(m.deploy), len(m.dev), strings.Join(m.issues, "; "))
	}
	fmt.Fprintf(out, "%d of %d can be deployed\n", ok, len(dirs))
	return nil
}

func object(v any) map[string]any { o, _ := v.(map[string]any); return o }
func list(v any) []any            { l, _ := v.([]any); return l }
