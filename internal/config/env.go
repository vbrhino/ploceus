package config

import (
	"os"
	"path/filepath"
)

var (
	Domain = Env("PLOCEUS_DOMAIN", "ploceus.localhost")
	// Empty is a setting of its own: the ingress controller listens on port 80.
	HTTPPort = set("PLOCEUS_HTTP_PORT", ":18088")
	// http or https; what the command makes of anything else is said where the addresses are shown.
	Scheme = Env("PLOCEUS_SCHEME", "http")
)

func Env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// set is Env, where an empty value counts too.
func set(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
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
