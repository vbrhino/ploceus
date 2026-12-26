package people

import (
	"strings"
	"testing"
)

// Catches: one account that is two people, because the address of its provider is written two ways.
func TestAnIssuerHasOneForm(t *testing.T) {
	if _, err := Issuer("http://localhost.."); err == nil || !strings.Contains(err.Error(), "empty part between dots") {
		t.Error(err)
	}
	for given, want := range map[string]string{
		"https://github.com/": GitHub, "HTTPS://GitHub.com.:443": GitHub, "http://login.example:80": "http://login.example",
		"http://login.ploceus.localhost:18088/": "http://login.ploceus.localhost:18088", "https://[::1]/a//": "https://[::1]/a",
	} {
		if got, err := Issuer(given); err != nil || got != want {
			t.Errorf("%s: %q %v", given, got, err)
		}
		if a, err := Find("", "bea", "7", given); err != nil || a.Issuer != want {
			t.Errorf("people add --issuer %s: %+v %v", given, a, err)
		}
	}
	for _, given := range []string{"github.com", "ftp://github.com", "https://", "https://u@github.com", "https://github.com/?a=1",
		"http://localhost..", "http://127.0.0.1..", "https://a..example", "https://.example", "https://."} {
		if _, err := Issuer(given); err == nil {
			t.Errorf("%s is one", given)
		}
		if _, err := Find("", "bea", "7", given); err == nil {
			t.Errorf("people add takes %s", given)
		}
	}
}
