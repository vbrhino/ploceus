package deploy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManifest(t *testing.T) {
	read := func(text string) *manifest {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "ploceus.yaml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		m, err := load(dir)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	if m := read("name: a"); m.infra != nil || len(m.issues) > 0 {
		t.Errorf("no infra section must stay unknown, got %+v %v", m.infra, m.issues)
	}
	if m := read("infra: {needs: []}"); m.infra == nil || len(m.infra.Needs) != 0 || len(m.issues) > 0 {
		t.Errorf("empty needs must be an explicit choice, got %+v %v", m.infra, m.issues)
	}
	for _, text := range []string{"infra: {needs: [a], version: 1.4.0-rc1}", "infra: {needs: [a], version: '>=1.2 <2 || 3.x'}"} {
		if m := read(text); len(m.issues) > 0 {
			t.Errorf("a version with a dash inside must stand, got %v", m.issues)
		}
	}
	for text, want := range map[string]string{
		"infra: {version: 1.0.0}":             "infra has no needs",
		"infra: {needs: [a], extra: 1}":       "extra",
		"infra: {needs: [a], version: 'x;y'}": "invalid infra version",
		// Catches: a version that starts with a dash, which fails later with an unclear error.
		"infra: {needs: [a], version: '-h'}":           "invalid infra version",
		"infra: {needs: [a], version: '--wait=false'}": "invalid infra version",
		"external: {}": `"external" is not supported`,
		// Catches: a repository that tells the builder which frontend to run or which cache folders to open.
		"build: {a: {args: [BUILDKIT_SYNTAX=x]}}": "BUILDKIT_SYNTAX can't be set",
		// Catches: an argument without a value, which buildx fills from its own environment: the login of the registry.
		"build: {a: {args: [DOCKER_AUTH_CONFIG]}}": "DOCKER_AUTH_CONFIG can't be set",
		// Catches: such a name that only shows after the variables are filled in.
		"build: {a: {args: {'BUILDKIT${NOPE}_CACHE_MOUNT_NS': other}}}": "can't be set",
	} {
		if m := read(text); !strings.Contains(strings.Join(m.issues, " "), want) {
			t.Errorf("%s: want %q, got %v", text, want, m.issues)
		}
	}
	if _, err := load(t.TempDir()); err == nil || !strings.Contains(err.Error(), "no ploceus.yaml") {
		t.Errorf("missing manifest: %v", err)
	}
}

// Catches: a name from a repository that gives the builder another output, such as a folder of the pod or the registry
// path of another environment.
func TestANameThatSaysMoreThanANameIsRefused(t *testing.T) {
	for text, refused := range map[string]bool{
		"name: shop\nbuild: {\"x,type=local,dest=/tmp,z=1\": .}\n": true,
		"name: \"shop,type=local\"\nbuild: {web: .}\n":             true,
		"name: My.shop_1\nbuild: {web-2.a_b: .}\n":                 false,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "ploceus.yaml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		issues, err := Issues(dir)
		if err != nil || (len(issues) > 0) != refused {
			t.Errorf("%q: %v %v", text, issues, err)
		}
	}
}
