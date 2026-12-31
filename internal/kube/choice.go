package kube

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
)

// Choice is the record of the one cluster that the folder of the credentials belongs to.
type Choice struct {
	Version     int    `json:"version"`
	Server      string `json:"server"`
	Certificate string `json:"certificate"` // Fingerprint of the certificate authority
	How         string `json:"how"`         // ByLoginAt or ByAdmin
	// Login is the address of the server that was signed in to.
	Login  string    `json:"login,omitempty"`
	Chosen time.Time `json:"chosen"`
	// The scheme and the port that the server told at the last sign-in, for the addresses that are shown. Optional: a
	// record of before, or of cluster use, has none, and an older command line passes them over.
	Scheme string `json:"scheme,omitempty"`
	Port   string `json:"port,omitempty"`
}

const (
	ByLoginAt = "login"
	ByAdmin   = "admin"
)

const choiceForm = 1

var (
	fingerprint = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	port        = regexp.MustCompile(`^:(6553[0-5]|655[0-2][0-9]|65[0-4][0-9]{2}|6[0-4][0-9]{3}|[1-5][0-9]{4}|[1-9][0-9]{0,3})$`)
)

// ChoiceFile is where the record of the folder is.
func ChoiceFile() string { return filepath.Join(config.Home(), "cluster.json") }

// ReadChoice gives the record of the folder, and false when there is none. A record that can't be read is an error,
// never none; that error doesn't match os.ErrNotExist, which would pass the file over for another.
func ReadChoice() (Choice, bool, error) {
	var c Choice
	file := ChoiceFile()
	if _, err := os.Lstat(file); errors.Is(err, os.ErrNotExist) {
		return c, false, nil
	}
	raw, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(raw, &c)
	}
	if err == nil {
		err = c.check()
	}
	if err != nil {
		return Choice{}, false, fmt.Errorf("can't read which cluster this folder belongs to; remove %s by hand: %s", file, err.Error())
	}
	return c, true, nil
}

func (c Choice) check() error {
	_, err := comparable(c.Server)
	switch {
	case c.Version != choiceForm:
		return fmt.Errorf("form %d, not %d", c.Version, choiceForm)
	case err != nil:
		return fmt.Errorf("server: %w", err)
	case !fingerprint.MatchString(c.Certificate):
		return errors.New("no fingerprint of a certificate")
	case c.How != ByAdmin && c.How != ByLoginAt:
		return fmt.Errorf("chosen by %q", c.How)
	case c.How == ByLoginAt && c.Login == "":
		return errors.New("no address of the sign-in")
	case c.Chosen.IsZero():
		return errors.New("no time of the choice")
	case c.Scheme != "" && c.Scheme != "http" && c.Scheme != "https":
		return fmt.Errorf("scheme %q, neither http nor https", c.Scheme)
	case c.Port != "" && !port.MatchString(c.Port):
		return fmt.Errorf("port %q, not empty nor a colon and a number from 1 to 65535", c.Port)
	}
	return nil
}

// WriteChoice makes or replaces the record, beside the file and renamed.
func WriteChoice(c Choice) error {
	c.Version = choiceForm
	if err := c.check(); err != nil {
		return err
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return writeBeside(ChoiceFile(), append(raw, '\n'))
}

// writeBeside replaces file by one that only its owner reads, beside it and renamed.
func writeBeside(file string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(file), filepath.Base(file)+".*") // made with 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // nothing is left of it once it is renamed
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), file)
}

// RemoveChoice removes the record.
func RemoveChoice() error { return os.Remove(ChoiceFile()) }

// Elsewhere says whether the folder belongs to a cluster that isn't on this machine.
func Elsewhere() (bool, error) {
	_, there, err := elsewhere()
	return there, err
}

// elsewhere is the record, and whether it names a cluster that isn't on this machine.
func elsewhere() (Choice, bool, error) {
	c, chosen, err := ReadChoice()
	return c, chosen && !Local(c.Server), err
}

// OnlyHere refuses command in a folder of a cluster elsewhere: it needs what only the local installation has, and
// what that takes on a server would reach every environment.
func OnlyHere(command string) error {
	if InCluster() {
		return nil
	}
	c, there, err := elsewhere()
	if err != nil || !there {
		return err
	}
	page := "use the page of the server"
	switch {
	case c.Login != "":
		page += " at " + c.Login
	case command == "ui":
		page = "use ploceus ui --cluster"
	}
	return fmt.Errorf("%s works with a cluster on this machine only; this folder belongs to %s: %s", command, c.Server, page)
}

// Address is what stands before and after the host of the addresses of the services that are shown.
type Address struct {
	Scheme string // http or https
	Port   string // empty, or a colon and a number
}

// At is the address of one host.
func (a Address) At(host string) string { return a.Scheme + "://" + host + a.Port }

// Shown is what stands before and after the host in the addresses that are shown. A setting that is named
// (PLOCEUS_SCHEME, PLOCEUS_HTTP_PORT) wins, each for itself; else the scheme and the port that a sign-in of this
// folder kept, also no port; else, in a folder of a cluster elsewhere, http and no port, because the ones of this machine mean
// nothing there; else the ones of the local cluster. A PLOCEUS_SCHEME that is neither http nor https is said, never
// taken for http; a record that can't be read is an error too.
func Shown() (Address, error) {
	scheme, err := shownScheme()
	if err != nil {
		return Address{}, err
	}
	p, err := shownPort()
	if err != nil {
		return Address{}, err
	}
	return Address{Scheme: scheme, Port: p}, nil
}

func shownScheme() (string, error) {
	if given, named := os.LookupEnv("PLOCEUS_SCHEME"); named {
		if given != "http" && given != "https" {
			return "", fmt.Errorf("PLOCEUS_SCHEME, the setting scheme of the chart, is %q and neither http nor https", given)
		}
		return given, nil
	}
	c, chosen, err := ReadChoice()
	if err != nil {
		return "", err
	}
	if chosen && c.Scheme != "" {
		return c.Scheme, nil
	}
	return config.Scheme, nil
}

func shownPort() (string, error) {
	// The server of a cluster names its port, so it needn't read the record of a folder; and a port set to empty is
	// a setting of its own.
	if _, named := os.LookupEnv("PLOCEUS_HTTP_PORT"); named {
		return config.HTTPPort, nil
	}
	c, chosen, err := ReadChoice()
	if err != nil {
		return "", err
	}
	switch {
	// With a scheme the server told its settings, so an empty port is what it told.
	case chosen && (c.Port != "" || c.Scheme != ""):
		return c.Port, nil
	case chosen && !Local(c.Server):
		return "", nil
	}
	return config.HTTPPort, nil
}

// Fit gives the scheme and the port that a server told at a sign-in, as the record of a folder can keep them: a
// wrong one is dropped, and the login goes on.
func Fit(scheme, givenPort string) (string, string) {
	if scheme != "http" && scheme != "https" {
		scheme = ""
	}
	if givenPort != "" && !port.MatchString(givenPort) {
		givenPort = ""
	}
	return scheme, givenPort
}

// Fingerprint is the SHA-256 of every certificate of an authority in PEM, so that one more isn't the same authority.
func Fingerprint(authority []byte) (string, error) {
	sum, found := sha256.New(), false
	for block, rest := pem.Decode(authority); block != nil; block, rest = pem.Decode(rest) {
		if block.Type == "CERTIFICATE" {
			sum.Write(block.Bytes)
			found = true
		}
	}
	if !found {
		return "", errors.New("no certificate")
	}
	return "sha256:" + hex.EncodeToString(sum.Sum(nil)), nil
}

// comparable is the address of an API server as two of them are compared. What it can't take isn't quoted: an address
// can hold a password.
func comparable(server string) (string, error) {
	u, err := url.Parse(server)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("not an https address of a host, without a user or a query")
	}
	return "https://" + strings.TrimSuffix(strings.ToLower(u.Host), ":443") + strings.TrimSuffix(u.EscapedPath(), "/"), nil
}

// Same says whether both are the one cluster, by address and certificate authority.
func (c Choice) Same(other Choice) bool {
	server, _ := comparable(c.Server)
	theirs, _ := comparable(other.Server)
	return server == theirs && c.Certificate == other.Certificate
}

// OnThisMachine tells whether the host of an address is this machine: more than Local, which alone needs no choice.
func OnThisMachine(address string) bool {
	u, err := url.Parse(address)
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && (ip.Unmap().IsLoopback() || ip.Unmap().IsUnspecified())
}

// Named is a cluster elsewhere as a server names it: https://host or https://host:port, and certificates alone as its
// authority. No error quotes them.
func Named(server, authority string) (Choice, error) {
	address := errors.New("its address isn't https://host or https://host:port")
	u, err := url.Parse(server)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || server != "https://"+u.Host || strings.HasSuffix(server, ":") {
		return Choice{}, address
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return Choice{}, address
		}
	}
	// Fingerprint passes over everything else, so that more than certificates would be kept unseen.
	const begin = "-----BEGIN "
	for rest := bytes.TrimSpace([]byte(authority)); len(rest) > 0; {
		block, after := pem.Decode(rest)
		if !bytes.HasPrefix(rest, []byte(begin+"CERTIFICATE-----")) || block == nil || len(block.Headers) != 0 || bytes.Count(rest[:len(rest)-len(after)], []byte(begin)) != 1 {
			return Choice{}, errors.New("its authority holds more than certificates")
		}
		rest = bytes.TrimSpace(after)
	}
	certificate, err := Fingerprint([]byte(authority))
	if err != nil {
		return Choice{}, errors.New("its authority has no certificate")
	}
	if server, err = comparable(server); err != nil {
		return Choice{}, address
	}
	return Choice{Server: server, Certificate: certificate}, nil
}

// cluster is the address and the fingerprint of the cluster of v, or why it can't be trusted.
func (v kubeconfigView) cluster() (server, certificate string, err error) {
	cluster := v.Clusters[0].Cluster
	server, err = comparable(cluster.Server)
	var authority []byte
	if err == nil {
		if authority, err = base64.StdEncoding.DecodeString(cluster.Data); err == nil {
			certificate, err = Fingerprint(authority)
		}
		if err != nil {
			err = errors.New("no certificate authority")
		}
	}
	switch {
	case cluster.Insecure:
		err = errors.New("insecure-skip-tls-verify")
	case cluster.Proxy != "":
		err = errors.New("a proxy-url")
	}
	return server, certificate, err
}

// matches refuses the file of k when it isn't of the cluster of the record. The file holds secrets, so nothing that
// kubectl says of it, and no error of reading that, goes into an error.
func (k Cluster) matches(c Choice) error {
	v, _, err := k.view()
	if err != nil {
		return fmt.Errorf("refusing %s: kubectl can't tell which cluster it is of", k.Config)
	}
	server, certificate, err := v.cluster()
	if err != nil {
		return fmt.Errorf("refusing %s in a folder that belongs to one cluster: %w", k.Config, err)
	}
	if chosen, _ := comparable(c.Server); server != chosen || certificate != c.Certificate {
		return fmt.Errorf("refusing API server %q with certificate %s of %s: this folder belongs to %q with certificate %s (ploceus cluster); "+
			"PLOCEUS_HOME names the folder of another", server, certificate, k.Config, chosen, c.Certificate)
	}
	return nil
}
