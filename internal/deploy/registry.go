package deploy

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"github.com/vbrhino/ploceus/internal/config"
)

// plainHTTP says whether the registry is asked without TLS.
func plainHTTP() bool { return config.Env("PLOCEUS_PLAIN_HTTP", "false") == "true" }

// registryCA is the file with the certificate of the authority of the registry: PLOCEUS_REGISTRY_CA, else
// .state/registry-ca.pem. It is empty when there is none: then the authorities of the system count. It refuses whatever
// would send the login over plain http, so it is asked before anything is built, asked or removed.
func registryCA() (string, error) {
	named := config.Env("PLOCEUS_REGISTRY_CA", "")
	file, err := filepath.Abs(cmp.Or(named, filepath.Join(config.Home(), "registry-ca.pem"))) // docker mounts no other
	if err == nil {
		_, err = os.Stat(file)
	}
	switch {
	case errors.Is(err, fs.ErrNotExist) && named == "":
		if plainHTTP() && loginFile() != "" {
			return "", errors.New("the registry has a login, in .state/registry.json or PLOCEUS_REGISTRY_LOGIN, and over plain http anybody on the network reads it: take PLOCEUS_PLAIN_HTTP away, or the login")
		}
		return "", nil
	case err != nil: // whoever names one doesn't mean the authorities of the system
		return "", fmt.Errorf("the authority of the registry can't be read: %w", err)
	case plainHTTP(): // the login would go out with nothing checked
		return "", fmt.Errorf("%s names the authority of the registry, and plain http checks no certificate: set PLOCEUS_PLAIN_HTTP=false or take the authority away", file)
	}
	return file, nil
}

// errCertificate is its own error: a registry that can't be trusted says nothing about which images it has.
var errCertificate = errors.New("the certificate of the registry can't be checked: another authority signed it, or the file of the authority holds none")

// untrusted is errCertificate with the authority that counted, and where one is named.
func untrusted() error {
	used := "no authority is named here"
	if ca, err := registryCA(); err == nil && ca != "" {
		used = "the authority is read from " + ca
	}
	hint := ""
	if config.Env("PLOCEUS_REGISTRY_CA", "") == "" && !inJob() { // then local/up.sh is what writes the file
		hint = "; for the local cluster, run local/up.sh"
	}
	return fmt.Errorf("%w; %s: PLOCEUS_REGISTRY_CA or .state/registry-ca.pem names it on a machine, registry.ca of the chart for the server%s", errCertificate, used, hint)
}

// certificateCodes are how curl ends when it doesn't trust the server, or can't read the authority. Also in askScript.
var certificateCodes = []int{60, 77}

// askSettings is what askScript reads on stdin to ask the registry, and says whether a login is in it. It adds to
// files what those settings name.
func askSettings(files map[string]string) (settings string, sent bool, err error) {
	login, err := curlLogin()
	if err != nil {
		return "", false, err
	}
	ca, err := registryCA()
	if err != nil || ca == "" {
		return login, login != "", err
	}
	if _, laptop := tools.(docker); laptop { // the settings name the file, and only docker knows it by another name
		files["/registry-ca.pem"], ca = ca, "/registry-ca.pem"
	}
	return curlCA(ca) + login, login != "", nil
}

// curlCA is the setting that makes "curl -K" trust this authority and no other.
func curlCA(file string) string {
	if file == "" {
		return ""
	}
	return "cacert = " + strconv.Quote(file) + "\n"
}
