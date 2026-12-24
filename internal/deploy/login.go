package deploy

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/vbrhino/ploceus/internal/config"
)

// loginFile is the file with the login of the registry, in the form of Docker's config.json. It is empty when there is
// none, as for a registry without one.
func loginFile() string {
	file, err := filepath.Abs(config.Env("PLOCEUS_REGISTRY_LOGIN", filepath.Join(config.Home(), "registry.json"))) // docker mounts no other
	if err != nil {
		return ""
	}
	if _, err := os.Stat(file); err != nil {
		return ""
	}
	return file
}

// curlLogin is what "curl -K -" reads to ask with the login: by stdin, so that it is in no argument.
func curlLogin() (string, error) {
	file := loginFile()
	if file == "" {
		return "", nil
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	var logins struct {
		Auths map[string]struct{ Auth string }
	}
	unread := json.Unmarshal(raw, &logins)
	auth := logins.Auths[registry].Auth
	if _, err := base64.StdEncoding.DecodeString(auth); unread != nil || err != nil || auth == "" { // nothing else in curl's settings
		return "", fmt.Errorf("%s holds no login for %s", file, registry)
	}
	return "header = \"Authorization: Basic " + auth + "\"\n", nil
}

// loginRefused says what to do when the registry doesn't answer without another login than the one that was sent.
func loginRefused(sent bool) error {
	if sent {
		return errors.New("the registry refuses the login: local/up.sh sets it again, elsewhere the Secret of registry.login is wrong")
	}
	return errors.New("the registry asks for a login and there is none here: local/up.sh writes .state/registry.json, elsewhere registry.login of the chart names it")
}

// refusedByRegistry says whether a build failed because this registry, and not that of a base image, wanted a login.
func refusedByRegistry(printed string) bool {
	for line := range strings.Lines(printed) {
		if strings.Contains(line, registry+"/") && strings.Contains(line, "401 Unauthorized") {
			return true
		}
	}
	return false
}
