package main

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/kubetest"
)

// authority is PEM for a certificate authority of these names; the record of the folder and its file agree on one.
func authority(names ...string) []byte {
	var all []byte
	for _, name := range names {
		all = append(all, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte(name)})...)
	}
	return all
}

// belonging is a folder of the credentials of its own that belongs to the cluster at server, or to none without one,
// with the file of the environment that fits it. It gives every call its kubectl wrote down.
func belonging(t *testing.T, server string) (calls func() string) {
	t.Helper()
	dir, bin := t.TempDir(), t.TempDir()
	ca := authority("chosen")
	raw, err := json.Marshal(map[string]any{"clusters": []any{map[string]any{"cluster": map[string]any{
		"server": server, "certificate-authority-data": base64.StdEncoding.EncodeToString(ca)}}}})
	if err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
printf '%s\n' "$*" >> "` + bin + `/calls"
case "$*" in
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *"config view --raw --minify --flatten -o json"*) printf '%s' '` + string(raw) + `';;
  *) echo '{"items":[]}';;
esac`
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "alpha.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("PLOCEUS_CONFIG", filepath.Join(dir, "config.yaml"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	if server != "" {
		certificate, err := kube.Fingerprint(ca)
		if err != nil {
			t.Fatal(err)
		}
		c := kube.Choice{Server: server, Certificate: certificate, How: kube.ByAdmin, Chosen: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
		if err := kube.WriteChoice(c); err != nil {
			t.Fatal(err)
		}
	}
	return func() string { b, _ := os.ReadFile(filepath.Join(bin, "calls")); return string(b) }
}

// httpPort is what the program has of PLOCEUS_HTTP_PORT: named, so set to port even when that is empty, or not named
// at all, which config makes the port of the local cluster.
func httpPort(t *testing.T, port string, named bool) {
	t.Helper()
	t.Setenv("PLOCEUS_HTTP_PORT", port)
	if !named {
		os.Unsetenv("PLOCEUS_HTTP_PORT") // t.Setenv puts the value back when the test ends
		port = ":18088"
	}
	was := config.HTTPPort
	config.HTTPPort = port
	t.Cleanup(func() { config.HTTPPort = was })
}

// Catches: the port of the local cluster in the address of a service, in a folder that belongs to a cluster elsewhere;
// that port gone where it means something; and a port that is named left out of the address.
func TestStatusShowsAnAddressWithAPortOnlyWhereItMeansSomething(t *testing.T) {
	const ask = `get ingress -o jsonpath={range .items[*].spec.rules[*]}http://{.host}`
	for name, c := range map[string]struct {
		server, port string // server: the record of the folder, port: PLOCEUS_HTTP_PORT
		named        bool
		shown        string // the port that belongs in the address
	}{
		"without a record":        {shown: ":18088"},
		"of this machine":         {server: kubetest.HereServer, shown: ":18088"},
		"elsewhere":               {server: kubetest.ThereServer, shown: ""},
		"elsewhere, a port named": {server: kubetest.ThereServer, port: ":2", named: true, shown: ":2"},
	} {
		calls := belonging(t, c.server)
		httpPort(t, c.port, c.named)
		said, err := ploceus("status", "-n", "alpha")
		want := ask + c.shown + `{"\n"}{end}`
		if err != nil || !strings.Contains(calls(), want) {
			t.Errorf("%s: %q %v, called %s", name, said, err, calls())
		}
	}
}
