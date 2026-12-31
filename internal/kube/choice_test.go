package kube

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
)

const (
	secret    = "s3cret-of-the-file"
	chosenURL = "https://api.example.test:6443"
)

func authority(names ...string) []byte {
	var all []byte
	for _, name := range names {
		all = append(all, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte(name)})...)
	}
	return all
}

// kubeconfig is what "kubectl config view" says of a file of this cluster, with a token.
func kubeconfig(server string, ca []byte, more map[string]any) string {
	cluster := map[string]any{"server": server, "certificate-authority-data": base64.StdEncoding.EncodeToString(ca)}
	for k, v := range more {
		cluster[k] = v
	}
	raw, _ := json.Marshal(map[string]any{"clusters": []any{map[string]any{"cluster": cluster}},
		"users": []any{map[string]any{"user": map[string]any{"token": secret}}}})
	return string(raw)
}

// folder is a state folder with these files, a home folder of its own, and a kubectl that shows the file that
// KUBECONFIG names, else that of the home folder.
func folder(t *testing.T, files map[string]string) (dir string, calls func() string) {
	t.Helper()
	dir, bin, home := t.TempDir(), t.TempDir(), t.TempDir()
	script := `#!/bin/sh
echo "$* $KUBECONFIG" >> "` + bin + `/calls"
file="${KUBECONFIG:-$HOME/.kube/config}"
case "$*" in
  *"config view --raw --minify --flatten -o json"*)
    if grep -q '^fails' "$file"; then cat "$file" >&2; exit 1; fi
    cat "$file";;
  *jsonpath=*server*) printf https://127.0.0.1:1;;
  *) exit 1;;
esac`
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("PLOCEUS_HOME", dir)
	t.Setenv("HOME", home)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	return dir, func() string { b, _ := os.ReadFile(filepath.Join(bin, "calls")); return string(b) }
}

func choose(t *testing.T, server string) {
	t.Helper()
	chooseShown(t, server, "", "")
}

// chooseShown makes the record of the folder as a login at a server that told scheme and port would leave it.
func chooseShown(t *testing.T, server, scheme, port string) {
	t.Helper()
	certificate, err := Fingerprint(authority("chosen"))
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteChoice(Choice{Server: server, Certificate: certificate, How: ByAdmin, Chosen: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Scheme: scheme, Port: port}); err != nil {
		t.Fatal(err)
	}
}

// Catches: the file of the chosen cluster refused, also when its address is only written differently.
func TestTheFileOfTheChosenClusterIsTaken(t *testing.T) {
	for chosen, file := range map[string]string{
		chosenURL:                        chosenURL,
		"https://api.example.test":       "https://API.Example.test:443/",
		"https://Api.example.test:443":   "https://api.example.test",
		"https://[2001:DB8::1]:443/k8s/": "https://[2001:db8::1]/k8s",
		"https://127.0.0.1:6443":         "https://127.0.0.1:6443",
	} {
		_, calls := folder(t, map[string]string{"admin.yaml": kubeconfig(file, authority("chosen"), nil), "alpha.yaml": kubeconfig(file, authority("chosen"), nil)})
		choose(t, chosen)
		if _, err := Admin(); err != nil {
			t.Errorf("%s as %s: %v", file, chosen, err)
		}
		if _, err := Developer("alpha"); err != nil {
			t.Errorf("%s as %s: %v", file, chosen, err)
		}
		if got := strings.Count(calls(), "\n"); got != 2 {
			t.Errorf("one question for each file, not %d: %s", got, calls())
		}
	}
}

// Catches: only the address or only the certificate compared, a file of this machine taken in a folder that belongs
// elsewhere, a file that can't be trusted, and a secret of the file in the error.
func TestAnotherFileIsRefused(t *testing.T) {
	ca := authority("chosen")
	for name, c := range map[string]struct{ file, says string }{
		"another certificate": {kubeconfig(chosenURL, authority("other"), nil), "belongs to"},
		"one more authority":  {kubeconfig(chosenURL, authority("chosen", "other"), nil), "belongs to"},
		"another address":     {kubeconfig("https://api.example.test:6444", ca, nil), "belongs to"},
		"another path":        {kubeconfig(chosenURL+"/clusters/other", ca, nil), "belongs to"},
		"this machine":        {kubeconfig("https://127.0.0.1:6443", ca, nil), "belongs to"},
		"insecure":            {kubeconfig(chosenURL, ca, map[string]any{"insecure-skip-tls-verify": true}), "insecure-skip-tls-verify"},
		"a proxy":             {kubeconfig(chosenURL, ca, map[string]any{"proxy-url": "http://u:" + secret + "@proxy.test"}), "a proxy-url"},
		"http":                {kubeconfig("http://api.example.test:6443", ca, nil), "not an https address"},
		"a password":          {kubeconfig("https://u:"+secret+"@api.example.test:6443", ca, nil), "not an https address"},
		"no authority":        {kubeconfig(chosenURL, nil, nil), "no certificate authority"},
		"not a certificate":   {kubeconfig(chosenURL, []byte(secret), nil), "no certificate authority"},
		"no base64":           {kubeconfig(chosenURL, ca, map[string]any{"certificate-authority-data": "%" + secret}), "no certificate authority"},
		"kubectl fails":       {"fails " + secret, "can't tell which cluster"},
		"no JSON":             {secret, "can't tell which cluster"},
		"no cluster":          {`{"users":[{"user":{"token":"` + secret + `"}}]}`, "can't tell which cluster"},
	} {
		// A sign-in that fits never takes the place of a file that is refused.
		folder(t, map[string]string{"alpha.yaml": c.file, LoginFile + ".yaml": kubeconfig(chosenURL, ca, nil)})
		choose(t, chosenURL)
		_, err := Developer("alpha")
		if err == nil || !strings.Contains(err.Error(), "refusing ") || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s shows a secret: %v", name, err)
		}
	}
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

// scheme is what the program has of PLOCEUS_SCHEME: named, so set even when that is empty, or not named at all.
func scheme(t *testing.T, given string, named bool) {
	t.Helper()
	t.Setenv("PLOCEUS_SCHEME", given)
	if !named {
		os.Unsetenv("PLOCEUS_SCHEME")
	}
}

// Catches: the port of the local cluster in a folder that belongs elsewhere, that port gone where it does mean
// something, a setting that is named taken for none, a scheme that is neither http nor https taken for http, a scheme
// or a port of the record passed over for one that is named, and a record that can't be read passed over for none.
func TestShownTakesEachSettingForItself(t *testing.T) {
	for name, c := range map[string]struct {
		server, port, scheme, keptScheme, keptPort string // server: the record of the folder; kept: what the login kept
		named, schemeNamed, broken                 bool
		wantScheme, wantPort, fails                string
	}{
		"nothing named, no record":           {wantScheme: "http", wantPort: ":18088"},
		"nothing named, this machine":        {server: "https://127.0.0.1:6443", wantScheme: "http", wantPort: ":18088"},
		"nothing named, elsewhere":           {server: chosenURL, wantScheme: "http"},
		"a port named, elsewhere":            {server: chosenURL, port: ":2", named: true, wantScheme: "http", wantPort: ":2"},
		"a port named empty, elsewhere":      {server: chosenURL, named: true, wantScheme: "http"},
		"a port named empty, no record":      {named: true, wantScheme: "http"},
		"both named, a broken record":        {scheme: "https", schemeNamed: true, port: ":2", named: true, broken: true, wantScheme: "https", wantPort: ":2"},
		"a port named, a broken record":      {port: ":2", named: true, broken: true, fails: "can't read which cluster"},
		"a scheme named, a broken record":    {scheme: "https", schemeNamed: true, broken: true, fails: "can't read which cluster"},
		"nothing named, a broken record":     {broken: true, fails: "can't read which cluster"},
		"a scheme named https":               {scheme: "https", schemeNamed: true, wantScheme: "https", wantPort: ":18088"},
		"a scheme named empty":               {schemeNamed: true, fails: "PLOCEUS_SCHEME"},
		"a scheme that is ftp":               {scheme: "ftp", schemeNamed: true, fails: "ftp"},
		"a scheme with big letters":          {scheme: "HTTPS", schemeNamed: true, fails: "HTTPS"},
		"a record that kept both":            {server: chosenURL, keptScheme: "https", keptPort: ":8443", wantScheme: "https", wantPort: ":8443"},
		"a record that kept a scheme":        {server: "https://127.0.0.1:6443", keptScheme: "https", wantScheme: "https"},
		"a record that kept nothing":         {server: chosenURL, wantScheme: "http"},
		"a scheme named beside a record":     {server: chosenURL, keptScheme: "https", keptPort: ":8443", scheme: "http", schemeNamed: true, wantScheme: "http", wantPort: ":8443"},
		"a port named beside a record":       {server: chosenURL, keptScheme: "https", keptPort: ":8443", port: ":3", named: true, wantScheme: "https", wantPort: ":3"},
		"a port named empty beside a record": {server: chosenURL, keptScheme: "https", keptPort: ":8443", named: true, wantScheme: "https", wantPort: ""},
	} {
		folder(t, nil)
		if c.server != "" {
			chooseShown(t, c.server, c.keptScheme, c.keptPort)
		}
		if c.broken {
			if err := os.WriteFile(ChoiceFile(), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		httpPort(t, c.port, c.named)
		scheme(t, c.scheme, c.schemeNamed)
		got, err := Shown()
		if c.fails != "" {
			if err == nil || !strings.Contains(err.Error(), c.fails) || got != (Address{}) {
				t.Errorf("%s: %+v %v", name, got, err)
			}
			continue
		}
		if err != nil || got.Scheme != c.wantScheme || got.Port != c.wantPort {
			t.Errorf("%s: %+v %v, want %s%s", name, got, err, c.wantScheme, c.wantPort)
		}
	}
}

// Catches: a record of a cluster on this machine not held to: clusters here share their address, so another certificate
// or port is all that tells another one.
func TestARecordOfThisMachineRefusesAnotherCluster(t *testing.T) {
	const here = "https://127.0.0.1:6443"
	for name, file := range map[string]string{
		"another certificate": kubeconfig(here, authority("other"), nil),
		"another port":        kubeconfig("https://127.0.0.1:7443", authority("chosen"), nil),
		"elsewhere":           kubeconfig(chosenURL, authority("chosen"), nil),
	} {
		for _, identity := range []string{"alpha", LoginFile} {
			folder(t, map[string]string{identity + ".yaml": file})
			choose(t, here)
			if _, err := Developer("alpha"); err == nil || !strings.Contains(err.Error(), "belongs to") {
				t.Errorf("%s in %s.yaml: %v", name, identity, err)
			}
		}
	}
}

// Catches: a refusal that doesn't name both clusters.
func TestARefusalNamesBothClusters(t *testing.T) {
	folder(t, map[string]string{"admin.yaml": kubeconfig("https://other.example.test", authority("other"), nil)})
	choose(t, chosenURL)
	_, err := Admin()
	theirs, _ := Fingerprint(authority("other"))
	ours, _ := Fingerprint(authority("chosen"))
	for _, want := range []string{"https://other.example.test", theirs, chosenURL, ours} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("no %s in %v", want, err)
		}
	}
}

// Catches: KUBECONFIG, or the current context of a home folder, taken as the file or making a record.
func TestNoVariableAndNoHomeFolderChooses(t *testing.T) {
	other := kubeconfig("https://other.example.test", authority("other"), nil)
	outside := func(t *testing.T) {
		home := os.Getenv("HOME")
		if err := os.Mkdir(filepath.Join(home, ".kube"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".kube", "config"), []byte(other), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("KUBECONFIG", filepath.Join(home, ".kube", "config"))
	}
	t.Run("with a record", func(t *testing.T) {
		dir, calls := folder(t, map[string]string{"admin.yaml": kubeconfig(chosenURL, authority("chosen"), nil)})
		outside(t)
		choose(t, chosenURL)
		if _, err := Admin(); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(calls(), " "+filepath.Join(dir, "admin.yaml")+"\n") {
			t.Errorf("called %s", calls())
		}
	})
	t.Run("without a file", func(t *testing.T) {
		_, calls := folder(t, nil)
		outside(t)
		choose(t, chosenURL)
		if _, err := Admin(); !errors.Is(err, os.ErrNotExist) || calls() != "" {
			t.Errorf("%v, called %s", err, calls())
		}
	})
	t.Run("without a record", func(t *testing.T) {
		dir, calls := folder(t, map[string]string{"admin.yaml": ""})
		outside(t)
		if _, err := Admin(); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(calls(), " "+filepath.Join(dir, "admin.yaml")+"\n") {
			t.Errorf("called %s", calls())
		}
		if _, err := os.Lstat(ChoiceFile()); !errors.Is(err, os.ErrNotExist) {
			t.Error("a record was made")
		}
	})
}

// Catches: a damaged record counting as none, so that a cluster of this machine is taken, or as a missing file, so
// that the sign-in is.
func TestADamagedRecordIsAnError(t *testing.T) {
	folder(t, nil)
	choose(t, chosenURL)
	whole, err := os.ReadFile(ChoiceFile())
	if err != nil {
		t.Fatal(err)
	}
	change := func(old, new string) string { return strings.Replace(string(whole), old, new, 1) }
	for name, record := range map[string]string{
		"cut off": string(whole[:len(whole)/2]), "empty": "", "null": "null", "nothing in it": "{}",
		"newer": change(`"version":1`, `"version":2`), "no server": change(chosenURL, ""),
		"no certificate": change("sha256:", ""), "another way": change(`"how":"admin"`, `"how":"variable"`),
		"login without address": change(`"how":"admin"`, `"how":"login"`), "no time": change("2026-01-02T03:04:05Z", "0001-01-01T00:00:00Z"),
		// Catches: a scheme or a port in the record that is neither http nor https nor a colon and a number from 1
		// to 65535, which no server may make a command show.
		"a scheme of javascript":    change(`"how":"admin"`, `"how":"admin","scheme":"javascript"`),
		"a scheme with big letters": change(`"how":"admin"`, `"how":"admin","scheme":"HTTPS"`),
		"a port of nothing":         change(`"how":"admin"`, `"how":"admin","port":":0"`),
		"a port above the last":     change(`"how":"admin"`, `"how":"admin","port":":99999"`),
		"a port of 65536":           change(`"how":"admin"`, `"how":"admin","port":":65536"`),
		"a port that is a path":     change(`"how":"admin"`, `"how":"admin","port":"/x"`),
		"a port without a colon":    change(`"how":"admin"`, `"how":"admin","port":"8443"`),
		"a folder":                  "", "a link to nothing": "",
	} {
		// The files of this machine that a folder without a record takes.
		folder(t, map[string]string{"alpha.yaml": "", LoginFile + ".yaml": ""})
		switch name {
		case "a folder":
			err = os.Mkdir(ChoiceFile(), 0o700)
		case "a link to nothing":
			err = os.Symlink("gone", ChoiceFile())
		default:
			err = os.WriteFile(ChoiceFile(), []byte(record), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		_, chosen, err := ReadChoice()
		if err == nil || chosen {
			t.Errorf("%s: read as %v %v", name, chosen, err)
		}
		if _, err := Elsewhere(); err == nil {
			t.Errorf("%s: known where", name)
		}
		if _, err := Developer("alpha"); err == nil || errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), ChoiceFile()) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Catches: a record that others can read, one beside which a part of it stays, and a folder that belongs elsewhere
// said to be of this machine, or the other way around.
func TestARecordIsWrittenWholeAndSaysWhere(t *testing.T) {
	dir, _ := folder(t, nil)
	for _, server := range []string{"", "https://127.0.0.1:6443", chosenURL} {
		if server != "" {
			choose(t, server)
		}
		elsewhere, err := Elsewhere()
		if err != nil || elsewhere != (server == chosenURL) {
			t.Errorf("%q elsewhere: %v %v", server, elsewhere, err)
		}
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	if info, err := files[0].Info(); err != nil || info.Mode().Perm() != 0o600 {
		t.Error(info.Mode(), err)
	}
	if err := WriteChoice(Choice{Server: chosenURL}); err == nil {
		t.Error("wrote a record that can't be read")
	}
	if c, chosen, err := ReadChoice(); err != nil || !chosen || c.Server != chosenURL {
		t.Error(c, chosen, err)
	}
	if err := RemoveChoice(); err != nil {
		t.Fatal(err)
	}
	if _, chosen, err := ReadChoice(); err != nil || chosen {
		t.Error(chosen, err)
	}
}

// Catches: a refusal without the cluster, an empty address of the server, and a command that goes ahead in a folder
// whose record can't be read.
func TestOnlyHere(t *testing.T) {
	folder(t, nil)
	choose(t, chosenURL)
	for command, then := range map[string]string{"ui": "use ploceus ui --cluster", "push": "use the page of the server"} {
		want := command + " works with a cluster on this machine only; this folder belongs to " + chosenURL + ": " + then
		if err := OnlyHere(command); err == nil || err.Error() != want {
			t.Error(err)
		}
	}
	if err := os.WriteFile(ChoiceFile(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := OnlyHere("ui"); err == nil || !strings.Contains(err.Error(), ChoiceFile()) {
		t.Error(err)
	}
}

// Catches: a command that such a folder refuses, or a sign-in without the address, advised for a refused key.
func TestARefusedKeyElsewhereAdvisesASignInAtAnAddress(t *testing.T) {
	folder(t, nil)
	k := Cluster{Config: "/state/alpha.yaml", developer: "alpha"}
	if got := k.advice("You must be logged in to the server"); !strings.Contains(got, "ploceus env create alpha") {
		t.Error(got)
	}
	choose(t, chosenURL)
	want := "\nthe API server refuses /state/alpha.yaml: remove that file, so that the key of your sign-in is used, and run ploceus login <address>"
	if got := k.advice("You must be logged in to the server"); got != want {
		t.Error(got)
	}
}
