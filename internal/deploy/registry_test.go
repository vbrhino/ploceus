package deploy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
)

// authority makes one of its own, and a certificate for 127.0.0.1 that it signed. The certificates of httptest are all
// the same, so two of its servers can't show "another one".
func authority(t *testing.T) (ca []byte, server tls.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	// A name of its own: with that of another, the curl of macOS ends with another code than the one of a container.
	root := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: rand.Text()}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: root.NotBefore, NotAfter: root.NotAfter,
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	signed := func(c *x509.Certificate) []byte {
		der, err := x509.CreateCertificate(rand.Reader, c, root, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		return der
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: signed(root)}), tls.Certificate{Certificate: [][]byte{signed(leaf)}, PrivateKey: key}
}

// noted is a registry that has every image and notes what it gets.
type noted struct {
	url, host, ca string // ca is the file of the authority that signed its certificate
	mu            sync.Mutex
	got           []string // the Authorization of every request
}

func (n *noted) requests() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.got
}

func registryThatNotes(t *testing.T, withTLS bool) *noted {
	t.Helper()
	n := &noted{}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.got = append(n.got, r.Header.Get("Authorization"))
	}))
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	ca, cert := authority(t)
	if withTLS {
		s.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
		s.StartTLS()
	} else {
		s.Start()
	}
	t.Cleanup(s.Close)
	n.host = s.Listener.Addr().String()
	n.url, n.ca = "https://"+n.host, caFile(t, ca)
	return n
}

func caFile(t *testing.T, content []byte) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(file, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// trusting names the authority of the registry, as an installation does.
func trusting(t *testing.T, file string) {
	t.Helper()
	t.Setenv("PLOCEUS_PLAIN_HTTP", "false")
	t.Setenv("PLOCEUS_REGISTRY_CA", file)
}

// Catches: a login that is sent before the certificate is checked, or to whoever shows any, and a wrong certificate that
// reads as "the image is gone". The pod asks, and the script of a laptop with the same settings, both with a real curl.
func TestAnotherCertificateGetsNoLogin(t *testing.T) {
	another, _ := authority(t)
	for name, c := range map[string]struct {
		plain  bool
		ca     string // empty: that of the registry
		want   error
		asked  int
		exited int
	}{
		"its authority":     {asked: 2},
		"another authority": {ca: caFile(t, another), want: errCertificate, exited: untrustedCode},
		"an unreadable one": {ca: caFile(t, []byte("none")), want: errCertificate, exited: untrustedCode},
		"plain http there":  {plain: true, exited: imageGoneCode},
	} {
		t.Run(name, func(t *testing.T) {
			withLogin(t)
			n := registryThatNotes(t, !c.plain)
			trusting(t, c.ca)
			if c.ca == "" {
				trusting(t, n.ca)
			}
			was := tools
			tools = inPod{} // the settings then name the file as it is here
			t.Cleanup(func() { tools = was })
			image := n.url + "/v2/a/manifests/x"

			has, asked, err := tools.Has(image)
			if !errors.Is(err, c.want) || !asked || has != (c.asked > 0) {
				t.Errorf("has %t, asked %t: %v", has, asked, err)
			}
			if c.want != nil { // whoever reads it has to find the file or the setting that is wrong
				for _, named := range []string{c.ca, "PLOCEUS_REGISTRY_CA", ".state/registry-ca.pem", "registry.ca of the chart"} {
					if !strings.Contains(err.Error(), named) {
						t.Errorf("no %s in: %v", named, err)
					}
				}
			}

			settings, sent, err := askSettings(map[string]string{})
			if err != nil || !sent {
				t.Fatal(sent, err)
			}
			script := strings.NewReplacer("/work", t.TempDir()+"/work", "/tmp/ploceus.env", t.TempDir()+"/env").Replace(deployScript)
			cmd := exec.Command("bash", "-c", script, "deploy", image, t.TempDir())
			cmd.Stdin = strings.NewReader(settings)
			err = cmd.Run()
			code := 0
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				code = exit.ExitCode()
			}
			if code != c.exited || c.want != nil && !errors.Is(notStarted(err, sent), c.want) {
				t.Errorf("the script: %v, want %d", err, c.exited)
			}

			got := n.requests()
			if len(got) != c.asked || c.asked > 0 && got[0] != "Basic "+secret {
				t.Errorf("the registry got %q", got)
			}
		})
	}
}

// Catches: a Job that builds again, or for the first time sends its login, when the registry shows another certificate.
func TestAPodBuildsNothingForARegistryThatItDoesNotTrust(t *testing.T) {
	n := registryThatNotes(t, true)
	was := registry
	registry = n.host
	t.Cleanup(func() { registry = was })
	f := fakeCluster(t)
	dir := inAPod(t, f)
	login := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(login, []byte(`{"auths":{"`+n.host+`":{"auth":"`+secret+`"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLOCEUS_REGISTRY_LOGIN", login)
	trusting(t, n.ca)
	if err := ApplyJob(io.Discard, Source{Dir: dir, Name: "shop"}, jobCluster, jobPod, prepared(t, f, dir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.path("curl")); err != nil { // the real one from here on
		t.Fatal(err)
	}
	prepared(t, f, dir) // the control: it asks, and takes the image of before
	asked, builds := len(n.requests()), f.read("buildctl-ran")

	another, _ := authority(t)
	trusting(t, caFile(t, another))
	claim(f)
	_, err := PrepareJob(io.Discard, Source{Dir: dir, Commit: "abc", Ref: "main", Name: "shop"}, jobCluster, jobPod)
	if err == nil || !strings.Contains(err.Error(), "certificate of the registry") {
		t.Error(err)
	}
	if asked == 0 || len(n.requests()) != asked || strings.Count(builds, "\n") != 1 || f.read("buildctl-ran") != builds {
		t.Errorf("%d requests, then %d; builds:\n%s", asked, len(n.requests()), f.read("buildctl-ran"))
	}
}

// Catches: a question from a laptop without the authority, or one that names a file that its container doesn't have.
func TestALaptopAsksWithTheAuthority(t *testing.T) {
	f := fakeCluster(t)
	dir := running(t, f)
	withLogin(t)
	ca := caFile(t, []byte("made up"))
	trusting(t, ca)
	calls := recorded(t, f)
	deployed(t, f, dir, Source{})
	deployed(t, f, dir, Source{})
	asked := 0
	for _, call := range calls() {
		args, got, _ := strings.Cut(call, "\n")
		if !strings.Contains(args, "/manifests/") {
			continue
		}
		asked++
		if !strings.Contains(args, "-v "+ca+":/registry-ca.pem:ro") || !strings.Contains(got, `@stdin cacert = "/registry-ca.pem"`+"\n@stdin "+header) {
			t.Errorf("%s\n%s", args, got)
		}
	}
	if asked != 1 {
		t.Errorf("%d questions", asked)
	}
}

// Catches: Helm that isn't given the authority or plain http for our registry, that judges another registry by them, and a
// pod that names the file as only docker knows it.
func TestHelmChecksOurRegistryOnly(t *testing.T) {
	t.Setenv("PLOCEUS_HOME", t.TempDir())
	was, wasTools := config.Current, tools
	t.Cleanup(func() { config.Current, tools = was, wasTools })
	ca := caFile(t, []byte("made up"))
	for name, c := range map[string]struct {
		tools      Tools
		chart      string
		ca         string
		with, none []string
	}{
		"laptop": {docker{}, "oci://registry.local:5000/demo/infra", ca,
			[]string{"-v " + ca + ":/registry-ca.pem:ro", "--ca-file /registry-ca.pem"}, []string{"--plain-http"}},
		"pod":              {inPod{}, "oci://registry.local:5000/demo/infra", ca, []string{"--ca-file " + ca}, []string{"--plain-http"}},
		"another registry": {docker{}, "oci://registry.local:50001/infra", ca, nil, []string{"ca-file", "registry-ca", "--plain-http"}},
		"plain http":       {inPod{}, "oci://registry.local:5000/demo/infra", "", []string{"--plain-http"}, []string{"--ca-file"}},
		"plain, another":   {inPod{}, "oci://registry.example/infra", "", nil, []string{"--plain-http"}},
	} {
		tools, config.Current = c.tools, config.Config{InfraChart: c.chart}
		t.Setenv("PLOCEUS_REGISTRY_CA", c.ca)
		t.Setenv("PLOCEUS_PLAIN_HTTP", map[bool]string{true: "false", false: "true"}[c.ca != ""])
		cmd := helm(kube.Cluster{NS: "alpha", Config: "/tmp/kubeconfig"}, nil, "show", "chart", c.chart)
		args := strings.Join(cmd.Args, " ")
		for _, want := range c.with {
			if !strings.Contains(args, want) {
				t.Errorf("%s: no %s in %s", name, want, args)
			}
		}
		for _, not := range c.none {
			if strings.Contains(args, not) {
				t.Errorf("%s: %s in %s", name, not, args)
			}
		}
	}
}

// Catches: an authority that is lost, so that those of the system count instead, one in .state that isn't found, and plain
// http beside an authority, which would send the login with nothing checked.
func TestAnAuthorityThatCannotCountIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		named, plain, said string
		inState            bool
	}{
		"missing":                 {named: "no-such-file", plain: "false", said: "can't be read"},
		"plain http":              {named: "ca", plain: "true", said: "plain http checks no certificate"},
		"a login over plain http": {plain: "true", said: "over plain http anybody"},
		"plain, the one in state": {inState: true, plain: "true", said: "registry-ca.pem names the authority"},
	} {
		t.Run(name, func(t *testing.T) {
			f := fakeCluster(t)
			dir := inAPod(t, f)
			withLogin(t)
			f.write(t, "shop/ploceus.yaml", "name: shop\nbuild: {service: .}\ndeploy: [echo]\n") // no infra, so no Helm refuses it first
			file := c.named
			if file == "ca" {
				file = caFile(t, []byte("made up"))
			}
			if c.inState {
				f.write(t, "registry-ca.pem", "made up")
			}
			t.Setenv("PLOCEUS_REGISTRY_CA", file)
			t.Setenv("PLOCEUS_PLAIN_HTTP", c.plain)
			said := func(err error) {
				t.Helper()
				if err == nil || !strings.Contains(err.Error(), c.said) {
					t.Error(err)
				}
			}
			_, err := PrepareJob(io.Discard, Source{Dir: dir, Commit: "abc", Ref: "main", Name: "shop"}, jobCluster, jobPod)
			said(err)
			_, _, err = inPod{}.Has("http://registry.local:5000/v2/x/manifests/y")
			said(err)
			said(helm(f.k, nil, "show", "chart").Run()) // as a removal would
			if f.flagged("buildctl-ran") {
				t.Error("built")
			}
		})
	}
}

// Catches: a script that reads how curl ended for the last image only, and takes an earlier one that wasn't trusted for gone.
func TestOneUntrustedAnswerIsEnough(t *testing.T) {
	trusted, other := registryThatNotes(t, true), registryThatNotes(t, true)
	cmd := exec.Command("bash", "-c", deployScript, "deploy", other.url+"/v2/a/manifests/x "+trusted.url+"/v2/b/manifests/y", t.TempDir())
	cmd.Stdin = strings.NewReader(curlCA(trusted.ca))
	var exit *exec.ExitError
	if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != untrustedCode {
		t.Error(err)
	}
}

// Catches: a certificate that the curl of the images refuses, or a file it can't use, that reads as "the image is gone".
// The curl of this machine may end with other codes than theirs, so a stand-in ends with theirs.
func TestHowCurlEndsTellsACertificateFromAGoneImage(t *testing.T) {
	for name, c := range map[string]struct {
		exit, script int
		want         error
	}{
		"unknown certificate": {60, untrustedCode, errCertificate},
		"unusable file":       {77, untrustedCode, errCertificate},
		"no connection":       {7, imageGoneCode, nil},
	} {
		t.Run(name, func(t *testing.T) {
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "curl"), []byte("#!/bin/sh\ncat >/dev/null\nexit "+strconv.Itoa(c.exit)+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			t.Setenv("PLOCEUS_HOME", t.TempDir())
			trusting(t, caFile(t, []byte("made up")))
			image := "https://registry.local:5000/v2/a/manifests/x"

			has, _, err := inPod{}.Has(image)
			if has || !errors.Is(err, c.want) || c.want == nil && err != nil {
				t.Errorf("has %t: %v", has, err)
			}
			cmd := exec.Command("bash", "-c", deployScript, "deploy", image, t.TempDir())
			cmd.Stdin = strings.NewReader("")
			var exit *exec.ExitError
			if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != c.script {
				t.Errorf("the script: %v, want %d", err, c.script)
			}
		})
	}
}

// Catches: a removal that deletes the workloads and then fails at Helm, for want of the authority of the registry.
func TestNothingIsRemovedWithoutTheAuthority(t *testing.T) {
	f := fakeCluster(t)
	running(t, f)
	f.put(kube.ReposState, "shop", `{"resources":["deployment.apps/shop"]}`)
	t.Setenv("PLOCEUS_REGISTRY_CA", filepath.Join(t.TempDir(), "no-such-file"))
	err := Destroy(io.Discard, "shop", "alpha")
	if err == nil || !strings.HasPrefix(err.Error(), "nothing was removed: the authority of the registry can't be read") {
		t.Error(err)
	}
	if calls := f.calls(); strings.Contains(calls, "delete ") {
		t.Errorf("removed all the same:\n%s", calls)
	}
}
