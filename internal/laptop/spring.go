package laptop

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"
)

const springKey = "SPRING_APPLICATION_JSON"

var yamlDocument = regexp.MustCompile(`(?m)^---.*$`)

// springOverrides finds addresses of services in the Spring configuration of a checkout and says what they are on this
// machine. Spring gives these precedence over its files, so nothing has to be edited.
func springOverrides(dir, ns string, ports map[string]int) (map[string]any, error) {
	found := map[string]any{}
	for _, pattern := range []string{"src/main/resources", "*/src/main/resources"} {
		for _, name := range []string{"application.yml", "application.yaml"} {
			files, err := filepath.Glob(filepath.Join(dir, pattern, name))
			if err != nil {
				return nil, err
			}
			for _, file := range files {
				raw, err := os.ReadFile(file)
				if err != nil {
					return nil, err
				}
				for _, text := range yamlDocument.Split(string(raw), -1) {
					var doc map[string]any
					if yaml.Unmarshal([]byte(text), &doc) != nil {
						continue // Spring will say what is wrong with it
					}
					flat := map[string]any{}
					flatten("", doc, flat)
					if flat["spring.config.activate.on-profile"] != nil {
						continue
					}
					overrides(flat, ns, ports, found)
				}
			}
		}
	}
	return found, nil
}

func flatten(prefix string, value any, into map[string]any) {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			if prefix != "" {
				key = prefix + "." + key
			}
			flatten(key, child, into)
		}
	case []any:
		for i, child := range v {
			flatten(fmt.Sprintf("%s[%d]", prefix, i), child, into)
		}
	default:
		into[prefix] = v
	}
}

var hostKey = regexp.MustCompile(`(?i)(host|hostname|server|servername)$`)

// overrides translates addresses. A bare name counts only where a host is meant: "type: redis" is not an address.
func overrides(flat map[string]any, ns string, ports map[string]int, into map[string]any) {
	for key, value := range flat {
		text, ok := value.(string)
		if !ok {
			continue
		}
		if local := localize(text, ns, ports); local != text {
			into[key] = local
			continue
		}
		name := strings.TrimSuffix(strings.TrimSuffix(text, ".svc.cluster.local"), "."+ns)
		at := hostKey.FindStringIndex(key)
		if at == nil || !hasService(name, ports) {
			continue
		}
		into[key] = "localhost"
		suffix, port := key[at[0]:], "port" // "host: db" with "port: 1433" beside it
		if suffix == strings.ToUpper(suffix) {
			port = "PORT"
		} else if suffix[:1] == strings.ToUpper(suffix[:1]) {
			port = "Port"
		}
		if inside, err := strconv.Atoi(fmt.Sprint(flat[key[:at[0]]+port])); err == nil {
			if to := ports[portKey(name, inside)]; to > 0 {
				into[key[:at[0]]+port] = to
			}
		}
	}
}

func hasService(name string, ports map[string]int) bool {
	for key := range ports {
		if service, _, _ := strings.Cut(key, ":"); service == name {
			return true
		}
	}
	return false
}

// mergeSpring adds overrides to what the workload already passes in the same variable, which goes first.
func mergeSpring(existing string, found map[string]any) (string, error) {
	merged := map[string]any{}
	if existing != "" {
		var given map[string]any
		if err := json.Unmarshal([]byte(existing), &given); err != nil {
			return "", fmt.Errorf("%s of the workload: %w", springKey, err)
		}
		flatten("", given, merged)
	}
	for key, value := range found {
		if _, given := merged[key]; !given {
			merged[key] = value
		}
	}
	raw, err := json.Marshal(merged)
	return string(raw), err
}
