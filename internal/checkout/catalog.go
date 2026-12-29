package checkout

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/vbrhino/ploceus/internal/api"
	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/deploy"
	"sigs.k8s.io/yaml"
)

// Item is a repository of the catalog, with where its checkout is on this machine.
type Item struct {
	api.Item
	Dir string
}

// Catalog reads files like: repos: [{name: shop, path: ../shop}, {name: web, repository: https://...}].
// A path is relative to the file; without one the checkout is looked up in the repos folder.
func Catalog() ([]Item, error) {
	items, err := listed()
	if err != nil {
		return nil, err
	}
	inspect(items)
	return items, nil
}

// inspect says of each what it needs and why it can't be deployed, and puts those that can in front.
func inspect(items []Item) {
	logins := registryLogins()
	for i := range items {
		items[i].inspect(logins)
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Blocker == "" && items[j].Blocker != "" })
}

// find gives the repository of that name. Only two of the same name are looked into: the one that can be deployed wins.
func find(name string) (Item, error) {
	all, err := listed()
	if err != nil {
		return Item{}, err
	}
	same := slices.DeleteFunc(all, func(i Item) bool { return i.Name != name })
	if len(same) == 0 {
		return Item{}, fmt.Errorf("%q is not in the catalog", name)
	}
	if len(same) > 1 {
		inspect(same)
	}
	return same[0], nil
}

// listed reads the catalog files, without looking at the checkouts.
func listed() ([]Item, error) {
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
				Branch     string `json:"branch"`
			} `json:"repos"`
		}
		if err := yaml.UnmarshalStrict(raw, &doc); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		for _, r := range doc.Repos {
			item := Item{Item: api.Item{Name: r.Name, Repository: strings.TrimSuffix(r.Repository, ".git"), Branch: r.Branch, Needs: []string{}}}
			item.Dir = filepath.Join(config.Current.Repos, filepath.Base(item.Repository))
			if r.Path != "" {
				item.Dir = filepath.Join(filepath.Dir(file), r.Path)
			}
			items = append(items, item)
		}
	}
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
	if i.Branch == "" {
		i.Branch = mainBranch(i.Dir)
	}
	d := deploy.Describe(i.Dir)
	i.Version = d.Version
	if d.Needs != nil {
		i.Needs = d.Needs
	}
	if d.Problem != "" {
		i.Blocker = d.Problem
		return
	}
	for _, host := range config.Current.LoginRequired {
		if strings.Contains(d.Sources, host+"/") && !logins[host] {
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
