package platform

import (
	"regexp"
	"strings"
	"testing"
)

// Catches: an issuer that the chart drops, or one with a query that the server then refuses when somebody signs in.
func TestTheIssuerArrives(t *testing.T) {
	got := text(t, render(t, "--set", "login.issuer=https://idp.example/tenant/")["ConfigMap ploceus-system/ploceus-login"])
	if !strings.Contains(got, "issuer: https://idp.example/tenant/") {
		t.Error(got)
	}
	if out, err := helm(t, "--set", "login.issuer=https://idp.example/?tenant=a"); err == nil || !regexp.MustCompile(`login[./]issuer`).MatchString(out) {
		t.Errorf("%v: %.600s", err, out)
	}
}
