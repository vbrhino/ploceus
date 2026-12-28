package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// config puts a config file of its own in front of Load, and keeps Home out of the folder of the test binary.
func config(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLOCEUS_CONFIG", file)
	t.Setenv("PLOCEUS_HOME", filepath.Join(dir, ".state"))
	return dir
}

// Load writes the settings of the whole program into Current; every test that calls it leaves it as it found it.
func restore(t *testing.T) {
	t.Helper()
	was := Current
	t.Cleanup(func() { Current = was })
}

// Catches: variables whose keys would be looked up in a ClusterSecretStore with no name.
func TestVariablesNeedASecretStore(t *testing.T) {
	restore(t)
	config(t, "variables:\n  TOKEN: secret/key\n")
	err := Load()
	if err == nil || !strings.Contains(err.Error(), "secretStore") {
		t.Fatalf("variables without a secretStore: %v", err)
	}
}

// Catches: a key with a typo that silently does nothing.
func TestAnUnknownKeyIsRefused(t *testing.T) {
	restore(t)
	config(t, "repos: /srv/repos\ncatalog: /srv/catalog.yaml\n")
	if err := Load(); err == nil {
		t.Fatal("a key nobody reads loaded without a word")
	}
}

// Catches: a config file that cannot be read, taken for no config file at all.
func TestAnUnreadableConfigIsAnError(t *testing.T) {
	restore(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "config.yaml")
	if err := os.Mkdir(file, 0o755); err != nil { // a folder where a file belongs
		t.Fatal(err)
	}
	t.Setenv("PLOCEUS_CONFIG", file)
	t.Setenv("PLOCEUS_HOME", filepath.Join(dir, ".state"))
	if err := Load(); err == nil {
		t.Fatal("an unreadable config loaded as an empty one")
	}
}

// Catches: a first run without a config file, which is normal and must not fail.
func TestNoConfigFileIsFine(t *testing.T) {
	restore(t)
	dir := t.TempDir()
	t.Setenv("PLOCEUS_CONFIG", filepath.Join(dir, "config.yaml"))
	t.Setenv("PLOCEUS_HOME", filepath.Join(dir, ".state"))
	if err := Load(); err != nil {
		t.Fatalf("no config file: %v", err)
	}
}

// Catches: ~/ sent on as it stands, and a path without it taken apart.
func TestPathsAreExpanded(t *testing.T) {
	restore(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	config(t, "repos: ~/repos\ninfraValues: ~/values.yaml\ncatalogs:\n- ~/catalog.yaml\n- /srv/other.yaml\n")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "repos"); Current.Repos != want {
		t.Errorf("repos %q, want %q", Current.Repos, want)
	}
	if want := filepath.Join(home, "values.yaml"); Current.InfraValues != want {
		t.Errorf("infraValues %q, want %q", Current.InfraValues, want)
	}
	want := []string{filepath.Join(home, "catalog.yaml"), "/srv/other.yaml"}
	if len(Current.Catalogs) != 2 || Current.Catalogs[0] != want[0] || Current.Catalogs[1] != want[1] {
		t.Errorf("catalogs %v, want %v", Current.Catalogs, want)
	}
}

// Catches: catalogs that default to a folder next to the wrong home.
func TestCatalogsDefaultNextToTheStateFolder(t *testing.T) {
	restore(t)
	dir := config(t, "repos: /srv/repos\n")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "local", "catalog.yaml")
	if len(Current.Catalogs) != 1 || Current.Catalogs[0] != want {
		t.Errorf("catalogs %v, want %v", Current.Catalogs, want)
	}
}

// Catches: an installation that names its infra chart in the environment and is ignored.
func TestInfraChartFromTheEnvironment(t *testing.T) {
	restore(t)
	config(t, "infraChart: oci://in/the/file\n")
	t.Setenv("PLOCEUS_INFRA_CHART", "oci://from/the/environment")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if Current.InfraChart != "oci://from/the/environment" {
		t.Errorf("infraChart %q", Current.InfraChart)
	}
}

// Catches: an empty infraChart, which makes every helm call fail.
func TestInfraChartHasADefault(t *testing.T) {
	restore(t)
	config(t, "repos: /srv/repos\n")
	t.Setenv("PLOCEUS_INFRA_CHART", "")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if Current.InfraChart != "oci://registry.local:5000/demo/demo-infra" {
		t.Errorf("infraChart %q", Current.InfraChart)
	}
}

// Catches: a second Load that keeps fields of the first, from a file that no longer has them.
func TestLoadStartsFromEmpty(t *testing.T) {
	restore(t)
	config(t, "secretStore: store\nvariables:\n  TOKEN: secret/key\n")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	config(t, "repos: /srv/repos\n")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if len(Current.Variables) != 0 || Current.SecretStore != "" {
		t.Errorf("left over: variables %v, secretStore %q", Current.Variables, Current.SecretStore)
	}
}
