package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"sigs.k8s.io/yaml"
)

// config holds what differs per installation. It lives outside the project, so company names never end up in it.
type config struct {
	Repos         string            `json:"repos"`         // folder that holds the checkouts
	Catalogs      []string          `json:"catalogs"`      // files that list the repos
	InfraChart    string            `json:"infraChart"`    // oci:// address of the shared infra chart
	InfraValues   string            `json:"infraValues"`   // extra values for that chart
	LoginRequired []string          `json:"loginRequired"` // registries that refuse anonymous pulls
	SecretStore   string            `json:"secretStore"`   // ClusterSecretStore for variables
	Variables     map[string]string `json:"variables"`     // variable name -> key in the secret store
}

var cfg config

func loadConfig() error {
	user, _ := os.UserHomeDir()
	file := env("PLOCEUS_CONFIG", filepath.Join(user, ".config", "ploceus", "config.yaml"))
	cfg = config{}
	raw, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := yaml.UnmarshalStrict(raw, &cfg); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	if len(cfg.Variables) > 0 && cfg.SecretStore == "" {
		return fmt.Errorf("%s: variables need a secretStore", file)
	}
	expand := func(p string) string {
		if strings.HasPrefix(p, "~/") {
			return filepath.Join(user, p[2:])
		}
		return p
	}
	cfg.Repos, cfg.InfraValues = expand(cfg.Repos), expand(cfg.InfraValues)
	for i := range cfg.Catalogs {
		cfg.Catalogs[i] = expand(cfg.Catalogs[i])
	}
	if len(cfg.Catalogs) == 0 {
		cfg.Catalogs = []string{filepath.Join(filepath.Dir(home()), "local", "catalog.yaml")}
	}
	cfg.InfraChart = env("PLOCEUS_INFRA_CHART", cfg.InfraChart)
	if cfg.InfraChart == "" {
		cfg.InfraChart = "oci://registry.local:5000/demo/demo-infra"
	}
	return nil
}
