package secrets

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/url"
	"time"

	"github.com/vbrhino/ploceus/internal/jobs"
)

// Nothing renews these certificates.
const years = 10

// issued is a certificate with its key, as PEM and only in memory.
type issued struct {
	certificate *x509.Certificate
	signer      *ecdsa.PrivateKey
	cert, key   []byte
}

// issue makes a key and signs template for it, by the authority, or by itself without one.
func issue(template x509.Certificate, authority *issued) (issued, error) {
	var i issued
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return i, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return i, err
	}
	now := time.Now()
	template.SerialNumber = serial
	template.NotBefore, template.NotAfter = now.Add(-time.Hour), now.AddDate(years, 0, 0) // a clock can be behind
	template.BasicConstraintsValid = true
	parent, signer := &template, key
	if authority != nil {
		parent, signer = authority.certificate, authority.signer
	}
	raw, err := x509.CreateCertificate(rand.Reader, &template, parent, &key.PublicKey, signer)
	if err != nil {
		return i, err
	}
	if i.certificate, err = x509.ParseCertificate(raw); err != nil {
		return i, err
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return i, err
	}
	i.signer = key
	i.cert = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw})
	i.key = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})
	return i, nil
}

// webhookCertificate is its own authority, so that the values of the chart take it as it is.
func webhookCertificate() (issued, error) {
	name := "webhook." + system + ".svc"
	return issue(x509.Certificate{Subject: pkix.Name{CommonName: name}, DNSNames: []string{name}, IsCA: true,
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}, nil)
}

// builderCertificates are the builder's and the one that deploys show it, of an authority whose key is dropped here.
func builderCertificates() (authority []byte, server, client issued, err error) {
	at, err := url.Parse(jobs.BuilderAddress)
	if err != nil {
		return nil, server, client, err
	}
	ca, err := issue(x509.Certificate{Subject: pkix.Name{CommonName: "ploceus builder authority"}, IsCA: true,
		KeyUsage: x509.KeyUsageCertSign}, nil)
	if err != nil {
		return nil, server, client, err
	}
	server, err = issue(x509.Certificate{Subject: pkix.Name{CommonName: "buildkit"},
		DNSNames: []string{at.Hostname()}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}, &ca)
	if err != nil {
		return nil, server, client, err
	}
	client, err = issue(x509.Certificate{Subject: pkix.Name{CommonName: "client"},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, &ca)
	return ca.cert, server, client, err
}
