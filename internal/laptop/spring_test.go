package laptop

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSpringConfigurationIsTranslated(t *testing.T) {
	dir := t.TempDir()
	resources := filepath.Join(dir, "app", "src", "main", "resources")
	if err := os.MkdirAll(resources, 0o700); err != nil {
		t.Fatal(err)
	}
	text := `datasource: {host: db, port: 1433, database: db}
copy.host: ${datasource.host}
---
spring.cache.type: redis
spring.data.redis:
  host: redis
  port: 6379
flags.url: ${FLAGS:http://flags:8080/api}
servers: ["cache:11211", "api.example:8080"]
broken: @not yaml@
---
flags.url: http://flags:8080/api
servers: ["db:1433", "api.example:8080"]
---
spring.config.activate.on-profile: other
flags.url: http://flags:8080/other
`
	if err := os.WriteFile(filepath.Join(resources, "application.yaml"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := springOverrides(dir, "alpha", map[string]int{"db:1433": 18101, "redis:6379": 6379, "flags:8080": 18100})
	want := map[string]any{"datasource.host": "localhost", "datasource.port": 18101, "flags.url": "http://localhost:18100/api", "servers[0]": "localhost:18101"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v, err %v", got, want, err)
	}
	if merged, err := mergeSpring(`{"flags":{"url":"mine"}}`, map[string]any{"flags.url": "x", "a": 1}); err != nil || merged != `{"a":1,"flags.url":"mine"}` {
		t.Errorf("%s %v", merged, err)
	}
}

func TestHostAndPortVariables(t *testing.T) {
	got := map[string]any{}
	overrides(map[string]any{"DB_HOST": "db.alpha.svc.cluster.local", "DB_PORT": "1433", "PROFILE": "db", "dbHost": "db", "dbPort": "1433"}, "alpha", map[string]int{"db:1433": 18101}, got)
	if want := (map[string]any{"DB_HOST": "localhost", "DB_PORT": 18101, "dbHost": "localhost", "dbPort": 18101}); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
}
