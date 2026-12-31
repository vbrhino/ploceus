package webhook

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// certificate is the pair of the two files, looked at again at a new connection: a tool that renews the Secret changes
// them in the pod.
type certificate struct {
	certFile, keyFile string
	every             time.Duration // between two looks
	read              func(string) ([]byte, error)
	log               io.Writer

	current atomic.Pointer[tls.Certificate]

	// Only for who looks.
	mu           sync.Mutex
	looked       time.Time
	certPEM, key []byte
	said         string
}

func newCertificate(certFile, keyFile string) *certificate {
	return &certificate{certFile: certFile, keyFile: keyFile, every: 10 * time.Second, read: os.ReadFile, log: os.Stderr}
}

// load takes the pair of the files when it differs from the current one.
func (c *certificate) load() error {
	cert, err := c.read(c.certFile)
	if err != nil {
		return err
	}
	key, err := c.read(c.keyFile)
	if err != nil {
		return err
	}
	if c.current.Load() != nil && bytes.Equal(cert, c.certPEM) && bytes.Equal(key, c.key) {
		return nil
	}
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return fmt.Errorf("certificate %s and key %s: %w", c.certFile, c.keyFile, err)
	}
	c.certPEM, c.key = cert, key
	c.current.Store(&pair)
	return nil
}

// get never waits for another connection that reads: that one has the current pair meanwhile.
func (c *certificate) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	if c.mu.TryLock() {
		defer c.mu.Unlock()
		if time.Since(c.looked) >= c.every {
			c.looked = time.Now()
			said := ""
			if err := c.load(); err != nil {
				said = err.Error()
				if said != c.said {
					fmt.Fprintf(c.log, "the certificate of before stays: %s\n", said)
				}
			}
			c.said = said
		}
	}
	return c.current.Load(), nil
}
