package login

import (
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
	"sigs.k8s.io/yaml"
)

// The addresses of github.com, for settings that name no provider.
const (
	githubAuthorize = people.GitHub + "/login/oauth/authorize"
	githubToken     = people.GitHub + "/login/oauth/access_token"
)

// Settings are what an installation sets for sign-in: the file that the chart renders from "login" in its values, and
// the client secret in a file of its own.
type Settings struct {
	ClientID      string   `json:"clientID"`
	Address       string   `json:"address"` // of the page: the one place where codes go
	Organisations []string `json:"organisations"`
	Authorize     string   `json:"authorize"`
	Token         string   `json:"token"`
	API           string   `json:"api"`
	Insecure      bool     `json:"insecure"` // allows http
	// OpenID is the setting "issuer": the address of an OpenID Connect provider, as written. It takes the place of the
	// addresses above and of the organisations.
	OpenID string `json:"issuer"`
	// Admin names the first global admin; see FirstAdmin.
	Admin *Admin `json:"admin"`

	Secret string `json:"-"`
	Issuer string `json:"-"` // of OpenID, else the start of Authorize: it decides whose accounts these are
}

// Admin is the setting "admin": an account of the provider of these settings.
type Admin struct {
	Name string `json:"name"`
	ID   string `json:"id"` // the number of the account at GitHub, the sub at an OpenID provider
}

// FirstAdmin is the account of the setting "admin", nil without one. A wrong one names nobody and turns nothing off.
func (s Settings) FirstAdmin() (*people.Account, error) {
	if s.Admin == nil {
		return nil, nil
	}
	wrong := func(format string, args ...any) error {
		return fmt.Errorf("login.admin names nobody: "+format, args...)
	}
	name := kube.OneLine(s.Admin.Name, 60)
	subject, ok := people.Subject(s.OpenID == "", s.Admin.ID)
	switch {
	case name == "":
		return nil, wrong("it has no name")
	case ok && subject != "":
		return &people.Account{Issuer: s.Issuer, Subject: subject, Login: name}, nil
	case s.OpenID == "":
		return nil, wrong("id is the number of the account at GitHub, not %q", s.Admin.ID)
	}
	return nil, wrong("id is the sub of the account, not %q: %s", s.Admin.ID, people.SubRule)
}

// Where the pod of the server has the two files: platform/chart/templates/server.yaml mounts them there.
const (
	SettingsFile = "/etc/ploceus-login/login.yaml"
	SecretFile   = "/etc/ploceus-login-secret/client-secret"
)

// Object names the ConfigMap with the settings and the Secret with the client secret, both in ploceus-system.
const Object = "ploceus-login"

// Mounted reads them, each time: a Secret that was made later counts then.
func Mounted() (Settings, error) { return Read(SettingsFile, SecretFile) }

// Read gives the settings of two files, or why sign-in is off.
func Read(file, secretFile string) (Settings, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return Settings{}, off(noSettings)
	}
	var s Settings
	if err := yaml.UnmarshalStrict(raw, &s); err != nil {
		// Never passed over: a setting of a newer chart can be a restriction.
		if field := unknownField.FindStringSubmatch(err.Error()); field != nil {
			return Settings{}, off("this server doesn't know the setting %q: the name is misspelt, or the chart is newer than the server", field[1])
		}
		return Settings{}, off("the settings can't be read: %v", err)
	}
	if nothingSet(raw) { // before the secret: the chart writes {} for no settings, where no secret is missing yet
		return Settings{}, off(noSettings)
	}
	secret, err := os.ReadFile(secretFile)
	s.Secret = strings.TrimSpace(string(secret))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Settings{}, off("there is no client secret; an admin makes the Secret ploceus-login with client-secret, after deleting one without it, and restarts the server, see the guide")
	case err != nil:
		return Settings{}, off("the client secret can't be read: %v; an admin restarts the server, and looks at its logs if it stays", err)
	case s.Secret == "":
		return Settings{}, off("the client secret is empty; an admin runs kubectl -n ploceus-system delete secret ploceus-login, makes it again with client-secret and restarts the server, see the guide")
	}
	if err := s.check(); err != nil {
		return Settings{}, err
	}
	if err := s.secretFits(); err != nil {
		return Settings{}, err
	}
	return s, nil
}

const noSettings = "there are no settings; an admin runs local/sign-in.sh github <client ID> on the local cluster, and " +
	"elsewhere sets \"login\" in the values of the chart, see \"Signing in\" in the guide"

// nothingSet says that the file names no setting, also not an empty one.
func nothingSet(raw []byte) bool {
	var set map[string]any
	return yaml.Unmarshal(raw, &set) == nil && len(set) == 0
}

var unknownField = regexp.MustCompile(`unknown field "([^"]*)"`)

// standInSecret starts the client secret of the stand-in, which local/up.sh and local/sign-in.sh make.
const standInSecret = "stand-in-"

// secretFits keeps a real secret from the stand-in, and from anybody on the line: settings and secret are set one after
// the other, in any order.
func (s Settings) secretFits() error {
	plain, all := false, true
	for _, address := range []string{s.Authorize, s.Token, s.API, s.OpenID} {
		if address == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(address), "http:") {
			plain = true
		} else {
			all = false
		}
	}
	switch standIn := strings.HasPrefix(s.Secret, standInSecret); {
	case standIn && !all:
		return off("the client secret is the stand-in's and the provider isn't the stand-in; an admin runs kubectl -n ploceus-system delete secret ploceus-login, makes it again with the secret of the provider and restarts the server, see the guide")
	case !standIn && plain:
		return off("the provider is over http, where only the secret of the stand-in goes; an admin sets https addresses, or for the stand-in of a local cluster runs kubectl -n ploceus-system delete secret ploceus-login and then PLOCEUS_STAND_IN=1 local/up.sh")
	}
	return nil
}

func off(format string, args ...any) error {
	return fmt.Errorf("sign-in is off: "+format, args...)
}

var organisationName = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}$`)

// check refuses settings that would let somebody in by mistake, and fills in what follows from them.
func (s *Settings) check() error {
	if s.ClientID == "" || s.Address == "" {
		return off("the settings need clientID and address")
	}
	for _, org := range s.Organisations {
		if !organisationName.MatchString(org) { // it goes in an address
			return off("%q is not the name of an organisation", org)
		}
	}
	if err := s.provider(); err != nil {
		return err
	}
	return s.page()
}

// provider fills in the addresses of the provider, and the issuer.
func (s *Settings) provider() error {
	if s.OpenID != "" {
		return s.openID()
	}
	if s.Authorize == "" {
		if s.Token != "" || s.API != "" {
			return off("token and api go with authorize: set all three, or none for github.com")
		}
		s.Authorize = githubAuthorize
	}
	at, err := url.Parse(s.Authorize)
	if err != nil {
		return off("authorize is not an address")
	}
	issuer, err := people.Issuer(at.Scheme + "://" + at.Host)
	if err != nil {
		return off("authorize is not an address: %v", err)
	}
	s.Issuer = issuer
	switch issuer {
	case "http://github.com":
		return off("github.com is asked with https")
	case people.GitHub:
		// Elsewhere, somebody could make strangers into people of github.com.
		if s.Token != "" && s.Token != githubToken || s.API != "" && s.API != people.GitHubAPI {
			return off("with authorize at github.com, leave token and api out")
		}
		s.Token, s.API = githubToken, people.GitHubAPI
	}
	for _, address := range []string{s.Authorize, s.Token, s.API} {
		if err := s.scheme(address); err != nil {
			return err
		}
	}
	s.API = strings.TrimRight(s.API, "/")
	return nil
}

// openID takes the issuer alone: its addresses are the provider's to say, and an ignored organisation would let
// everybody ask.
func (s *Settings) openID() error {
	var more []string
	for _, setting := range []struct {
		name string
		set  bool
	}{{"authorize", s.Authorize != ""}, {"token", s.Token != ""}, {"api", s.API != ""}, {"organisations", len(s.Organisations) > 0}} {
		if setting.set {
			more = append(more, setting.name)
		}
	}
	if len(more) > 0 {
		return off("with issuer, leave %s out", strings.Join(more, ", "))
	}
	issuer, err := people.Issuer(s.OpenID)
	if err != nil {
		return off("issuer is not an address: %v", err)
	}
	if u, err := url.Parse(issuer); err != nil || u.Hostname() == "github.com" {
		return off("github.com doesn't go in issuer: leave issuer out")
	}
	s.Issuer = issuer
	return s.scheme(s.OpenID)
}

func (s *Settings) scheme(address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && u.Scheme != "http" {
		return off("%q is not an address such as https://host/path", address)
	}
	if u.Scheme == "http" && !s.Insecure {
		return off("%q has no https; only for a cluster of your own: insecure: true", address)
	}
	return nil
}

var hostName = regexp.MustCompile(`^[a-z0-9.-]+$`)

// page checks the address of the page, and keeps it in one form.
func (s *Settings) page() error {
	if err := s.scheme(s.Address); err != nil {
		return err
	}
	address, err := people.Issuer(s.Address) // the same form: no default port, no slash at the end
	u, parsed := url.Parse(address)
	if err != nil || parsed != nil || u.Path != "" {
		return off("address is that of the page, without a path: https://host or https://host:port")
	}
	host := u.Hostname()
	ip, noIP := netip.ParseAddr(host)
	if noIP != nil && !hostName.MatchString(host) {
		return off("%q is not the name or address of a host", host)
	}
	if u.Scheme == "http" && !local(host, ip, noIP) {
		return off("%q has no https; over http the page is only at a loopback address or a name that ends on .localhost", s.Address)
	}
	real := false
	for _, provider := range []string{s.Authorize, s.Token, s.API, s.OpenID} {
		real = real || strings.HasPrefix(strings.ToLower(provider), "https:")
	}
	if real && loopback(host, ip, noIP) {
		return off("the provider sends codes to any port of this machine; use an address with a name, not %s", host)
	}
	s.Address = address
	return nil
}

// local says whether the page may be asked over plain http at a host: only what never leaves this machine. Stricter than
// loopback, which also takes spellings that a browser could read as another address.
func local(host string, ip netip.Addr, noIP error) bool {
	if noIP == nil {
		return ip.Unmap().IsLoopback()
	}
	return host == "localhost" || strings.HasSuffix(host, ".localhost")
}

// Named says whether the page has an address other than one of this machine.
func (s Settings) Named() bool {
	u, err := url.Parse(s.Address)
	if err != nil {
		return false
	}
	ip, noIP := netip.ParseAddr(u.Hostname())
	return !loopback(u.Hostname(), ip, noIP)
}

// loopback says whether a host is this machine. A name that ends in a number is read by a browser as an address, in more
// spellings than netip knows, such as 127.1.
func loopback(host string, ip netip.Addr, noIP error) bool {
	if noIP == nil {
		ip = ip.Unmap()
		return ip.IsLoopback() || ip.IsUnspecified()
	}
	last := host[strings.LastIndex(host, ".")+1:]
	return host == "localhost" || strings.HasPrefix(last, "0x") || last != "" && strings.Trim(last, "0123456789") == ""
}

func (s Settings) redirect() string { return s.Address + "/" }

// Host is that of the page, as a browser names it in its requests.
func (s Settings) Host() string {
	_, host, _ := strings.Cut(s.Address, "://")
	return host
}

// Provider is the one of these settings. An OpenID Connect provider is asked for its addresses here, not in Read, which
// every request runs.
func (s Settings) Provider() (Provider, error) {
	if s.Issuer == "" {
		return nil, errors.New("sign-in is off")
	}
	if s.OpenID != "" {
		return discovered(s)
	}
	return github{s}, nil
}

// ClusterAddress is the address of the settings in the cluster when its host is a name, else "". The secret isn't read.
func ClusterAddress(k kube.Cluster) (string, error) {
	var s Settings
	raw, err := clusterSettings(k)
	if err == nil {
		err = yaml.Unmarshal(raw, &s)
	}
	if err != nil || s.Address == "" || !s.Named() {
		return "", err
	}
	return s.Address, nil
}

// ClusterSet says whether the settings in the cluster name anything: only then the server needs a client secret.
func ClusterSet(k kube.Cluster) (bool, error) {
	raw, err := clusterSettings(k)
	if err != nil {
		return false, err
	}
	return !nothingSet(raw), nil
}

func clusterSettings(k kube.Cluster) ([]byte, error) {
	var settings struct{ Data map[string]string }
	err := k.In("ploceus-system").Get(&settings, "configmap", Object)
	return []byte(settings.Data[path.Base(SettingsFile)]), err
}
