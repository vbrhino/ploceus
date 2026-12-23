package deploy

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/vbrhino/ploceus/internal/config"
	"sigs.k8s.io/yaml"
)

type Item struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Owner       string   `json:"owner"`
	Repository  string   `json:"repository"`
	Needs       []string `json:"needs"`
	Version     string   `json:"version"`
	Blocker     string   `json:"blocker"`
	Dir         string   `json:"-"`
}

// Catalog reads files like: repos: [{name: shop, path: ../shop}, {name: web, repository: https://...}].
// A path is relative to the file; without one the checkout is looked up in the repos folder.
func Catalog() ([]Item, error) {
	logins := registryLogins()
	items := []Item{}
	for _, file := range config.Current.Catalogs {
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		var doc struct {
			Repos []struct {
				Name       string `json:"name"`
				Path       string `json:"path"`
				Repository string `json:"repository"`
			} `json:"repos"`
		}
		if err := yaml.UnmarshalStrict(raw, &doc); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		for _, r := range doc.Repos {
			item := Item{Name: r.Name, Repository: strings.TrimSuffix(r.Repository, ".git"), Needs: []string{}}
			item.Dir = filepath.Join(config.Current.Repos, filepath.Base(item.Repository))
			if r.Path != "" {
				item.Dir = filepath.Join(filepath.Dir(file), r.Path)
			}
			item.inspect(logins)
			items = append(items, item)
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Blocker == "" && items[j].Blocker != "" })
	return items, nil
}

func (i *Item) inspect(logins map[string]bool) {
	if _, err := os.Stat(i.Dir); err != nil {
		i.Blocker = "Not checked out locally"
		return
	}
	var info struct {
		Metadata struct{ Description string }
		Spec     struct{ Owner string }
	}
	if raw, err := os.ReadFile(filepath.Join(i.Dir, "catalog-info.yaml")); err == nil {
		_ = yaml.Unmarshal([]byte(strings.SplitN(string(raw), "\n---", 2)[0]), &info)
	}
	i.Description, i.Owner = info.Metadata.Description, filepath.Base("/"+info.Spec.Owner)
	m, err := load(i.Dir)
	if err != nil {
		i.Blocker = err.Error()
		return
	}
	if m.infra != nil {
		i.Needs, i.Version = m.infra.Needs, m.infra.Version
	}
	if len(m.issues) > 0 {
		i.Blocker = "ploceus.yaml: " + m.issues[0]
		return
	}
	if len(m.deploy) == 0 {
		i.Blocker = "ploceus.yaml has no deploy section"
		return
	}
	sources := strings.Join(m.deploy, "\n")
	for _, b := range m.build {
		raw, _ := os.ReadFile(filepath.Join(i.Dir, b.context, b.dockerfile))
		sources += "\n" + string(raw)
	}
	for _, host := range config.Current.LoginRequired {
		if strings.Contains(sources, host+"/") && !logins[host] {
			i.Blocker = "Needs a login for " + host
		}
	}
}

// registryLogins lists the hosts Docker holds a login for; it never reads the logins themselves.
func registryLogins() map[string]bool {
	hosts := map[string]bool{}
	user, _ := os.UserHomeDir()
	raw, err := os.ReadFile(filepath.Join(user, ".docker", "config.json"))
	if err != nil {
		return hosts
	}
	var cfg struct {
		CredsStore string
		Auths      map[string]any
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return hosts
	}
	known := slices.Sorted(maps.Keys(cfg.Auths))
	if regexp.MustCompile(`^[a-z0-9-]+$`).MatchString(cfg.CredsStore) {
		if out, err := exec.Command("docker-credential-"+cfg.CredsStore, "list").Output(); err == nil {
			var stored map[string]string
			_ = json.Unmarshal(out, &stored)
			known = append(known, slices.Sorted(maps.Keys(stored))...)
		}
	}
	for _, h := range known {
		h = strings.TrimPrefix(strings.TrimPrefix(h, "https://"), "http://")
		hosts[strings.SplitN(h, "/", 2)[0]] = true
	}
	return hosts
}

// Branches lists what is already fetched; it does not contact the remote.
func Branches(dir string) []string {
	out, err := exec.Command("git", "-C", dir, "for-each-ref", "--sort=-committerdate", "--count=40",
		"--format=%(refname:short)", "refs/heads", "refs/remotes/origin").Output()
	list := []string{}
	if err != nil {
		return list
	}
	for _, b := range strings.Fields(string(out)) {
		if b != "origin" && b != "origin/HEAD" {
			list = append(list, b)
		}
	}
	return list
}

// checkout unpacks a ref next to the state, so the working copy of the user is never touched.
func checkout(dir, ref string) (path, commit string, err error) {
	if strings.HasPrefix(ref, "-") {
		return "", "", errors.New("invalid ref")
	}
	raw, err := exec.Command("git", "-C", dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}").Output()
	if err != nil {
		return "", "", errors.New("unknown ref " + ref)
	}
	commit = strings.TrimSpace(string(raw))
	parent, err := os.MkdirTemp(config.Home(), "src-")
	if err != nil {
		return "", "", err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(parent)
		}
	}()
	path = filepath.Join(parent, filepath.Base(dir)) // the directory name is the fallback project name
	if err := os.Mkdir(path, 0o700); err != nil {
		return "", "", err
	}
	archive := filepath.Join(parent, "src.tar")
	if out, err := exec.Command("git", "-C", dir, "archive", "-o", archive, commit).CombinedOutput(); err != nil {
		return "", "", errors.New(string(out))
	}
	if out, err := exec.Command("tar", "-xf", archive, "-C", path).CombinedOutput(); err != nil {
		return "", "", errors.New(string(out))
	}
	return path, commit, nil
}
