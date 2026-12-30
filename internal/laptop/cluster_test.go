package laptop

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/vbrhino/ploceus/internal/kube"
)

const otherCluster = "this kubeconfig is of another cluster than your sign-in: start the command again, or run ploceus login <address> for the other one"

// execInfo is what kubectl puts in KUBERNETES_EXEC_INFO; cluster is left out when it is empty.
func execInfo(cluster string) string {
	spec := `"interactive":false`
	if cluster != "" {
		spec += `,"cluster":` + cluster
	}
	return `{"apiVersion":"client.authentication.k8s.io/v1","kind":"ExecCredential","spec":{` + spec + `}}`
}

func execCluster(server, authority string) string {
	return `{"server":"` + server + `","certificate-authority-data":"` + base64.StdEncoding.EncodeToString([]byte(authority)) + `"}`
}

// asks runs `ploceus credentials` for a sign-in that has no key yet, so that a key that is given was asked of the server.
func asks(t *testing.T, server *stubServer, dir string, refused bool) {
	t.Helper()
	before := server.got()
	var out bytes.Buffer
	err := Credentials(&out, time.Now)
	switch {
	case !refused:
		if err != nil || !strings.Contains(out.String(), `"token":"KEY-`) {
			t.Error("refused", err, out.String())
		}
	case err == nil || err.Error() != otherCluster || out.Len() != 0:
		t.Error("given", err, out.String())
	case server.got() != before || kept(t, dir).Session != "SESSION-MARK":
		t.Error("asked the server, or lost the sign-in", server.got())
	}
}

// Catches: a key sent to a cluster with another address or another certificate than that of the sign-in, also when
// what kubectl says of the cluster is damaged or empty.
func TestAKeyGoesOnlyToTheClusterThatKubectlNames(t *testing.T) {
	same := execInfo(execCluster(theCluster, "CA"))
	for name, c := range map[string]struct {
		said    string
		refused bool
	}{
		"the same":            {same, false},
		"another address":     {execInfo(execCluster("https://127.0.0.1:3", "CA")), true},
		"another certificate": {execInfo(execCluster(theCluster, "OTHER")), true},
		"no JSON":             {"MARK", true},
		"cut off":             {same[:len(same)-3], true},
		"no cluster":          {execInfo(""), true},
		"an empty cluster":    {execInfo("{}"), true},
		"no server":           {execInfo(execCluster("", "CA")), true},
		"no certificate":      {execInfo(execCluster(theCluster, "")), true},
		"not base64":          {execInfo(`{"server":"` + theCluster + `","certificate-authority-data":"%MARK%"}`), true},
	} {
		t.Run(name, func(t *testing.T) {
			server, dir, _ := loginWorld(t)
			keep(t, dir, signedIn{Session: "SESSION-MARK", Until: time.Now().Add(time.Hour)})
			t.Setenv("KUBERNETES_EXEC_INFO", c.said)
			asks(t, server, dir, c.refused)
		})
	}
}

// Catches: a key without a look at the cluster when kubectl says nothing of it, a kubeconfig from before that is
// refused, one that kubectl rewrote as YAML that can't be read, and a kept key given without the look.
func TestWithoutTheClusterTheKubeconfigOfTheFolderCounts(t *testing.T) {
	// change makes of the kubeconfig that was written another one.
	type change func(file string) string
	as := func(old, new string) change {
		return func(file string) string { return strings.Replace(file, old, new, 1) }
	}
	before := as(`"provideClusterInfo":true`, `"provideClusterInfo":false`)
	address := as(theCluster, "https://127.0.0.1:3")
	certificate := as("Q0E=", "T1RIRVI=")
	rewritten := func(file string) string {
		out, err := yaml.JSONToYAML([]byte(file))
		if err != nil {
			panic(err)
		}
		return string(out)
	}
	for name, c := range map[string]struct {
		said    string
		file    change // nil: there is none
		refused bool
	}{
		"typed by hand":               {"", as("", ""), false},
		"rewritten as YAML":           {"", rewritten, false},
		"a file from before":          {execInfo(""), before, false},
		"one from before as YAML":     {execInfo(""), func(f string) string { return rewritten(before(f)) }, false},
		"damaged, a file from before": {"MARK", before, true},
		"a file that was read before": {execInfo(""), as("", ""), true},
		"the same, as YAML":           {execInfo(""), rewritten, true},
		"another address":             {"", address, true},
		"another certificate":         {"", certificate, true},
		"from before, another":        {execInfo(""), func(f string) string { return address(before(f)) }, true},
		"no file":                     {"", nil, true},
		"from before, no file":        {execInfo(""), nil, true},
		"a damaged file":              {"", func(string) string { return "MARK: [" }, true},
		"a file without a cluster":    {"", func(string) string { return "{}" }, true},
	} {
		t.Run(name, func(t *testing.T) {
			server, dir, _ := loginWorld(t)
			keep(t, dir, signedIn{Session: "SESSION-MARK", Until: time.Now().Add(time.Hour)})
			path := filepath.Join(dir, loginKubeconfig)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if c.file == nil {
				err = os.Remove(path)
			} else {
				err = os.WriteFile(path, []byte(c.file(string(raw))), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.said != "" {
				t.Setenv("KUBERNETES_EXEC_INFO", c.said)
			}
			asks(t, server, dir, c.refused)
			// The same with a key that is kept and good.
			s := kept(t, dir)
			s.Key, s.Asked, s.Renew = "KEPT", time.Now(), time.Now().Add(time.Minute)
			if err := writeLogin(dir, s); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			if err := Credentials(&out, time.Now); strings.Contains(out.String(), "KEPT") == c.refused || (err != nil) != c.refused {
				t.Error("kept key", err, out.String())
			}
		})
	}
}

// Catches: the cluster compared with a reading of before the lock, while somebody signed in at another one.
func TestASignInAtAnotherClusterWhileTheKeyIsWaitedFor(t *testing.T) {
	for name, key := range map[string]string{"with a good key": "KEY-OF-B", "without a key": ""} {
		t.Run(name, func(t *testing.T) {
			server, dir, _ := loginWorld(t)
			keep(t, dir, signedIn{Session: "a", Until: time.Now().Add(time.Hour), Key: "OLD"})
			t.Setenv("KUBERNETES_EXEC_INFO", execInfo(execCluster(theCluster, "CA")))
			other := signedIn{Session: "b", Until: time.Now().Add(time.Hour), Cluster: "https://127.0.0.1:3", Authority: "OTHER",
				Key: key, Asked: time.Now().Add(-time.Minute), Renew: time.Now().Add(time.Hour)}
			// The clock is first read between the reading without the lock and the lock.
			calls := 0
			now := func() time.Time {
				if calls++; calls == 1 {
					if err := writeLogin(dir, other); err != nil {
						t.Fatal(err)
					}
				}
				return time.Now()
			}
			var out bytes.Buffer
			if err := Credentials(&out, now); err == nil || err.Error() != otherCluster || out.Len() != 0 {
				t.Error(err, out.String())
			}
			if server.got() != "" || kept(t, dir).Session != "b" {
				t.Error(server.got())
			}
		})
	}
}

// Catches: a deploy that gets the key of a sign-in at another cluster than the one that it began with.
func TestADeployGetsNoKeyOfAnotherCluster(t *testing.T) {
	server, dir, _ := loginWorld(t)
	keep(t, dir, signedIn{Session: "SESSION-MARK", Until: time.Now().Add(time.Hour)})
	server.me = `{"login":"bea"}`
	if key, _, err := Key(context.Background(), here, time.Now); err != nil || key != "KEY-1" {
		t.Fatal(key, err)
	}
	if who, err := Account(context.Background(), here, time.Now); err != nil || who.Key != "KEY-1" {
		t.Fatal(who, err)
	}
	asked := server.got()
	for _, at := range []kube.Endpoint{{Server: "https://127.0.0.1:3", Authority: []byte("CA")}, {Server: theCluster, Authority: []byte("OTHER")}, {}} {
		if key, _, err := Key(context.Background(), at, time.Now); err == nil || err.Error() != otherCluster || key != "" {
			t.Error(key, err)
		}
		if who, err := Account(context.Background(), at, time.Now); err == nil || err.Error() != otherCluster || who.Key != "" {
			t.Error(who, err)
		}
	}
	if server.got() != asked {
		t.Error(server.got())
	}
}

// Catches: a kept sign-in without a certificate that counts as one with what names none.
func TestASignInWithoutACertificateGivesNoKey(t *testing.T) {
	server, dir, _ := loginWorld(t)
	if err := writeLogin(dir, signedIn{Session: "SESSION-MARK", Until: time.Now().Add(time.Hour), Cluster: theCluster}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBERNETES_EXEC_INFO", execInfo(execCluster(theCluster, "")))
	asks(t, server, dir, true)
}

// Catches: a sign-in that is missing or over without the address of the server of a cluster elsewhere, an empty
// Login written as an empty address, a record that can't be read with more than its sentence, and an address for
// the local cluster.
func TestASignInElsewhereNamesTheAddress(t *testing.T) {
	for name, c := range map[string]struct {
		prepare func(*testing.T, *stubServer, string)
		want    string
		is      error
	}{
		"not signed in": {
			prepare: func(t *testing.T, _ *stubServer, _ string) { recorded(t, kube.ByLoginAt) },
			want:    "not signed in: run ploceus login " + serverElsewhere,
			is:      errNotSignedIn,
		},
		"the session is over": {
			prepare: func(t *testing.T, server *stubServer, dir string) {
				recorded(t, kube.ByLoginAt)
				keep(t, dir, signedIn{Session: "SESSION-MARK", Until: time.Now().Add(time.Hour), Server: serverElsewhere,
					Cluster: clusterElsewhere, Authority: server.authority})
				server.status["key"] = 401
			},
			want: "your session is over: run ploceus login " + serverElsewhere,
			is:   errSessionOver,
		},
		"no address of the login": {
			prepare: func(t *testing.T, _ *stubServer, _ string) { recorded(t, kube.ByAdmin) },
			want:    "not signed in: run ploceus login <address of its server>",
			is:      errNotSignedIn,
		},
		"an admin's record with a kept address after a session that is over": {
			prepare: func(t *testing.T, server *stubServer, dir string) {
				recorded(t, kube.ByAdmin)
				keep(t, dir, signedIn{Session: "SESSION-MARK", Login: "bea", Until: time.Now().Add(time.Hour), Server: serverElsewhere,
					Cluster: clusterElsewhere, Authority: server.authority})
				server.status["key"] = 401
			},
			want: "your session is over: run ploceus login " + serverElsewhere,
			is:   errSessionOver,
		},
		"an admin's record with a kept address and no session": {
			prepare: func(t *testing.T, _ *stubServer, dir string) {
				recorded(t, kube.ByAdmin)
				keep(t, dir, signedIn{Server: serverElsewhere})
			},
			want: "not signed in: run ploceus login " + serverElsewhere,
			is:   errNotSignedIn,
		},
		"a record that can't be read": {
			prepare: func(t *testing.T, _ *stubServer, _ string) {
				recorded(t, kube.ByLoginAt)
				if err := os.WriteFile(kube.ChoiceFile(), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			want: "not signed in: run ploceus login",
			is:   errNotSignedIn,
		},
		"the local cluster": {
			prepare: func(t *testing.T, _ *stubServer, _ string) {
				if err := kube.WriteChoice(kube.Choice{Server: theCluster, Certificate: sumOf(t, pemOf("CERTIFICATE", "chosen")),
					How: kube.ByLoginAt, Login: serverElsewhere, Chosen: time.Now()}); err != nil {
					t.Fatal(err)
				}
			},
			want: "not signed in: run ploceus login",
			is:   errNotSignedIn,
		},
	} {
		t.Run(name, func(t *testing.T) {
			server, dir, _ := serverAway(t)
			c.prepare(t, server, dir)
			var out bytes.Buffer
			if err := Credentials(&out, time.Now); err == nil || err.Error() != c.want || !errors.Is(err, c.is) || out.Len() != 0 {
				t.Error(err, out.String())
			}
		})
	}
	for name, check := range map[string]func(*stubServer, string) error{
		"Account": func(_ *stubServer, _ string) error {
			_, err := Account(context.Background(), here, time.Now)
			return err
		},
		"Key": func(*stubServer, string) error {
			_, _, err := Key(context.Background(), here, time.Now)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			server, dir, _ := serverAway(t)
			recorded(t, kube.ByLoginAt)
			err := check(server, dir)
			if want := "not signed in: run ploceus login " + serverElsewhere; err == nil || err.Error() != want || !errors.Is(err, errNotSignedIn) {
				t.Error(err)
			}
		})
	}
}
