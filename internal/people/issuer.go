package people

import (
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
)

// Issuer is the one form of the address of a provider. It is part of the key of a person, so two spellings of it would
// be two people.
func Issuer(address string) (string, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", fmt.Errorf("%q is not the address of a provider: give it as https://host", address)
	}
	host, port := strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), u.Port()
	if u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80" {
		port = ""
	}
	// An empty label, as in "localhost..", is read by some as a name of its own and by others as the host without it.
	if slices.Contains(strings.Split(host, "."), "") {
		return "", fmt.Errorf("%q has a host with an empty part between dots: give it as https://host", address)
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return u.Scheme + "://" + host + strings.TrimRight(u.EscapedPath(), "/"), nil
}
