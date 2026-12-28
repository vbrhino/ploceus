package config

import (
	"os"
	"path/filepath"
	"testing"
)

// Catches: an ingress controller on port 80 that is shown with the port of the local cluster.
func TestAnEmptyPortIsNoPort(t *testing.T) {
	t.Setenv("PLOCEUS_HTTP_PORT", "")
	if got := set("PLOCEUS_HTTP_PORT", ":18088"); got != "" {
		t.Errorf("port %q", got)
	}
}

// Catches: a setting that is set to nothing, which means the default and not the empty string.
func TestAnEmptyEnvironmentVariableFallsBack(t *testing.T) {
	t.Setenv("PLOCEUS_DOMAIN", "")
	if got := Env("PLOCEUS_DOMAIN", "ploceus.localhost"); got != "ploceus.localhost" {
		t.Errorf("domain %q", got)
	}
	t.Setenv("PLOCEUS_DOMAIN", "env.example")
	if got := Env("PLOCEUS_DOMAIN", "ploceus.localhost"); got != "env.example" {
		t.Errorf("domain %q", got)
	}
}

// Catches: a home that ignores where the state really lies.
func TestHomeComesFromTheEnvironment(t *testing.T) {
	t.Setenv("PLOCEUS_HOME", filepath.Join(t.TempDir(), ".state"))
	if got := Home(); got != os.Getenv("PLOCEUS_HOME") {
		t.Errorf("home %q, want %q", got, os.Getenv("PLOCEUS_HOME"))
	}
}

// Catches: a state folder that is the folder of the command itself, or nothing at all.
func TestHomeSitsNextToTheCommand(t *testing.T) {
	t.Setenv("PLOCEUS_HOME", "")
	exe, err := os.Executable()
	if err != nil {
		t.Skip("no command to sit next to")
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	if got := Home(); got != filepath.Join(filepath.Dir(exe), ".state") {
		t.Errorf("home %q, want it next to %q", got, exe)
	}
}
