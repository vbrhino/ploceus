package laptop

import (
	"encoding/json"
	"testing"
)

func endpointList(t *testing.T, raw string) (all []endpoint) {
	t.Helper()
	var l []service
	if err := json.Unmarshal([]byte(raw), &l); err != nil {
		t.Fatal(err)
	}
	for _, s := range l {
		all = append(all, endpoint{name: s.Metadata.Name, service: s})
	}
	return all
}

func TestPortsAreStableAndLeaveRoomForTheLocalService(t *testing.T) {
	all := endpointList(t, `[{"metadata":{"name":"api"},"spec":{"ports":[{"port":8080}]}},{"metadata":{"name":"cache"},"spec":{"ports":[{"port":6379}]}},
	 {"metadata":{"name":"db"},"spec":{"ports":[{"port":5432}]}},{"metadata":{"name":"web"},"spec":{"ports":[{"port":80},{"port":8080}]}}]`)
	busy := map[int]bool{5432: true}
	free := func(p int) bool { return !busy[p] }
	first := assign(all, nil, free)
	if first["cache:6379"] != 6379 || first["db:5432"] == 5432 {
		t.Errorf("own port when free, another when not: %v", first)
	}
	used := map[int]bool{}
	for key, p := range first {
		if p == 8080 || p < 1024 || used[p] {
			t.Errorf("%s got port %d", key, p)
		}
		used[p] = true
	}
	delete(busy, 5432)
	if again := assign(all[1:], first, free); again["db:5432"] != first["db:5432"] || again["web:8080"] != first["web:8080"] {
		t.Errorf("ports moved: %v then %v", first, again)
	}
}

func TestLocalize(t *testing.T) {
	ports := map[string]int{"redis:6379": 6379, "db:1433": 18101, "api:8080": 18100, "my-api:8080": 18102, "web:80": 18103}
	for in, want := range map[string]string{
		"http://api:8080/x":                             "http://localhost:18100/x",
		"http://my-api:8080":                            "http://localhost:18102",
		"jdbc:sqlserver://db:1433;databaseName=api":     "jdbc:sqlserver://localhost:18101;databaseName=api",
		"redis.alpha.svc.cluster.local:6379,redis:6379": "localhost:6379,localhost:6379",
		"redis":                    "redis",
		"http://web/health":        "http://localhost:18103/health",
		"http://api:80801":         "http://api:80801",
		"https://api.example:8080": "https://api.example:8080",
		"other.api:8080":           "other.api:8080",
		"redis is fast":            "redis is fast",
	} {
		if got := localize(in, "alpha", ports); got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
}

func TestJavaOnlyLearnsNamesThatKeptTheirPort(t *testing.T) {
	options, moved := javaOptions("/a b/names.jar", map[string]int{"db:1433": 1433, "api:8080": 18100, "web:80": 18101, "web:9000": 9000})
	if options != `"-javaagent:/a b/names.jar" -Dploceus.names=db` || len(moved) != 2 {
		t.Errorf("%s, moved %v", options, moved)
	}
}
