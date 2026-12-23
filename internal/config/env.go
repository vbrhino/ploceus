package config

import (
	"os"
	"path/filepath"
)

var (
	Domain   = Env("PLOCEUS_DOMAIN", "ploceus.localhost")
	HTTPPort = Env("PLOCEUS_HTTP_PORT", ":18088")
)

func Env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func Home() string {
	if v := os.Getenv("PLOCEUS_HOME"); v != "" {
		return v
	}
	exe, err := os.Executable()
	if err != nil {
		return ".state"
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil { // the command may be linked into a folder on the PATH
		exe = real
	}
	return filepath.Join(filepath.Dir(exe), ".state")
}
