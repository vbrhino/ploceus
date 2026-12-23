package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"sigs.k8s.io/yaml"
)

// Config holds what differs per installation. It lives outside the project, so company names never end up in it.
type Config struct {
	Repos         string            `json:"repos"`         // folder that holds the checkouts
	Catalogs      []string          `json:"catalogs"`      // files that list the repos
	InfraChart    string            `json:"infraChart"`    // oci:// address of the shared infra chart
	InfraValues   string            `json:"infraValues"`   // extra values for that chart
	LoginRequired []string          `json:"loginRequired"` // registries that refuse anonymous pulls
	SecretStore   string            `json:"secretStore"`   // ClusterSecretStore for variables
	Variables     map[string]string `json:"variables"`     // variable name -> key in the secret store
}

var Current Config

func Load() error {
	user, _ := os.UserHomeDir()
	file := Env("PLOCEUS_CONFIG", filepath.Join(user, ".config", "ploceus", "config.yaml"))
	Current = Config{}
	raw, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := yaml.UnmarshalStrict(raw, &Current); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	if len(Current.Variables) > 0 && Current.SecretStore == "" {
		return fmt.Errorf("%s: variables need a secretStore", file)
	}
	expand := func(p string) string {
		if strings.HasPrefix(p, "~/") {
			return filepath.Join(user, p[2:])
		}
		return p
	}
	Current.Repos, Current.InfraValues = expand(Current.Repos), expand(Current.InfraValues)
	for i := range Current.Catalogs {
		Current.Catalogs[i] = expand(Current.Catalogs[i])
	}
	if len(Current.Catalogs) == 0 {
		Current.Catalogs = []string{filepath.Join(filepath.Dir(Home()), "local", "catalog.yaml")}
	}
	Current.InfraChart = Env("PLOCEUS_INFRA_CHART", Current.InfraChart)
	if Current.InfraChart == "" {
		Current.InfraChart = "oci://registry.local:5000/demo/demo-infra"
	}
	return nil
}
