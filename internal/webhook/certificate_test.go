package webhook

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type pair struct{ cert, key []byte }

func newPair(t *testing.T, name string) pair {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pair{pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw})}
}

// said is a log that connections write while the test reads it.
type said struct {
	mu   sync.Mutex
	text strings.Builder
}

func (s *said) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text.Write(p)
}

func (s *said) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text.String()
}

// files writes both files of a pair into the folder of a certificate.
func files(t *testing.T, c *certificate, p pair) {
	t.Helper()
	for file, raw := range map[string][]byte{c.certFile: p.cert, c.keyFile: p.key} {
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// onDisk is a certificate of files with this pair, which looks at them at every connection.
func onDisk(t *testing.T, p pair) (*certificate, *said) {
	t.Helper()
	dir := t.TempDir()
	c, log := newCertificate(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")), &said{}
	c.every, c.log = 0, log
	files(t, c, p)
	return c, log
}

// serve runs the server of the webhook, and gives the name in the certificate that a new connection gets.
func serve(t *testing.T, c *certificate) func() string {
	t.Helper()
	server, err := newServer(c)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.ServeTLS(l, "", "") }()
	t.Cleanup(func() { _ = server.Close(); <-done })
	return func() string {
		dialer := &net.Dialer{Timeout: 30 * time.Second}
		// Nothing to trust here: the test asks which certificate is given.
		conn, err := tls.DialWithDialer(dialer, "tcp", l.Addr().String(), &tls.Config{InsecureSkipVerify: true})
		if err != nil {
			t.Error(err)
			return ""
		}
		defer func() { _ = conn.Close() }()
		return conn.ConnectionState().PeerCertificates[0].Subject.CommonName
	}
}

// Catches: the certificate of the start given for ever.
func TestARenewedCertificateIsGiven(t *testing.T) {
	c, _ := onDisk(t, newPair(t, "one"))
	name := serve(t, c)
	if got := name(); got != "one" {
		t.Fatalf("at the start: %q", got)
	}
	files(t, c, newPair(t, "two"))
	if got := name(); got != "two" {
		t.Errorf("after other files: %q", got)
	}
}

// Catches: files that are halfway a swap, or gone, that end the service or fill the log, and a line of them in it.
func TestFilesThatDoNotFitKeepTheOldCertificate(t *testing.T) {
	one, two := newPair(t, "one"), newPair(t, "two")
	for name, c := range map[string]struct {
		broken func(*testing.T, *certificate)
		named  []string
	}{
		"half a swap":                       {func(t *testing.T, c *certificate) { files(t, c, pair{two.cert, one.key}) }, []string{"tls.crt", "tls.key", "does not match"}},
		"a key in place of the certificate": {func(t *testing.T, c *certificate) { files(t, c, pair{two.key, two.key}) }, []string{"tls.crt", "tls.key"}},
		"a certificate that is gone":        {func(t *testing.T, c *certificate) { remove(t, c.certFile) }, []string{"tls.crt", "no such file"}},
		"a key that is gone":                {func(t *testing.T, c *certificate) { remove(t, c.keyFile) }, []string{"tls.key", "no such file"}},
	} {
		t.Run(name, func(t *testing.T) {
			cert, log := onDisk(t, one)
			get := serve(t, cert)
			c.broken(t, cert)
			for range 3 {
				if got := get(); got != "one" {
					t.Fatalf("broken: %q", got)
				}
			}
			got := log.String()
			if strings.Count(got, "\n") != 1 {
				t.Errorf("logged %q", got)
			}
			for _, want := range c.named {
				if !strings.Contains(got, want) {
					t.Errorf("no %q in %q", want, got)
				}
			}
			for _, p := range []pair{one, two} {
				for _, line := range strings.Split(strings.TrimSpace(string(p.cert)+string(p.key)), "\n") {
					if strings.Contains(got, strings.Trim(line, "-")) {
						t.Errorf("logged a line of a file: %q", got)
					}
				}
			}
			files(t, cert, two)
			if got := get(); got != "two" {
				t.Errorf("whole again: %q", got)
			}
			// The same trouble after a good pair is news again.
			c.broken(t, cert)
			get()
			if got := log.String(); strings.Count(got, "\n") != 2 {
				t.Errorf("broken again: %q", got)
			}
		})
	}
}

// Catches: files that did not change read again: every look makes a new pair and stores it over the one of before.
func TestUnchangedFilesKeepTheSamePair(t *testing.T) {
	c, _ := onDisk(t, newPair(t, "one"))
	if err := c.load(); err != nil {
		t.Fatal(err)
	}
	same := c.current.Load()
	for range 3 {
		if err := c.load(); err != nil {
			t.Fatal(err)
		}
		if got := c.current.Load(); got != same {
			t.Fatal("a new pair from files that did not change")
		}
	}
}

// Catches: half written files remembered while the pair is refused: the next look takes them for unchanged and the
// trouble goes unseen.
func TestRefusedFilesAreNotRemembered(t *testing.T) {
	one, two := newPair(t, "one"), newPair(t, "two")
	c, _ := onDisk(t, one)
	if err := c.load(); err != nil {
		t.Fatal(err)
	}
	files(t, c, pair{two.cert, one.key}) // half a swap: a certificate and a key that do not match
	if err := c.load(); err == nil {
		t.Fatal("a mismatched pair loads")
	}
	if err := c.load(); err == nil {
		t.Error("the same broken files pass for unchanged")
	}
}

func remove(t *testing.T, file string) {
	t.Helper()
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
}

// Catches: files that are read at every connection.
func TestTheFilesAreReadOnceWithinTheLimit(t *testing.T) {
	c, _ := onDisk(t, newPair(t, "one"))
	c.every = time.Hour
	var mu sync.Mutex
	reads := map[string]int{}
	c.read = func(file string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		reads[filepath.Base(file)]++
		return os.ReadFile(file)
	}
	get := serve(t, c)
	for range 10 {
		get()
	}
	mu.Lock()
	defer mu.Unlock()
	if reads["tls.crt"] != 1 || reads["tls.key"] != 1 {
		t.Errorf("read %v", reads)
	}
}

// Catches: connections that all wait for one that reads the files.
func TestAConnectionDoesNotWaitForAnotherThatReads(t *testing.T) {
	c, _ := onDisk(t, newPair(t, "one"))
	get := serve(t, c)
	reading, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	c.read = func(file string) ([]byte, error) {
		once.Do(func() { close(reading); <-release })
		return os.ReadFile(file)
	}
	first := make(chan string, 1)
	go func() { first <- get() }()
	<-reading
	second := make(chan string, 1)
	go func() { second <- get() }()
	select {
	case got := <-second:
		if got != "one" {
			t.Errorf("meanwhile: %q", got)
		}
		close(release)
	case <-time.After(20 * time.Second):
		t.Error("waits for the other one")
		close(release)
		<-second
	}
	<-first
}

// Catches: a start without a good pair.
func TestNoStartWithoutAGoodPair(t *testing.T) {
	one, two := newPair(t, "one"), newPair(t, "two")
	for name, p := range map[string]pair{"of two pairs": {one.cert, two.key}, "empty": {}} {
		c, _ := onDisk(t, p)
		if _, err := newServer(c); err == nil {
			t.Errorf("%s: starts", name)
		}
	}
	c, _ := onDisk(t, one)
	remove(t, c.keyFile)
	if _, err := newServer(c); err == nil {
		t.Error("no key: starts")
	}
}
