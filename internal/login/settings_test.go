package login

import (
	"strings"
	"testing"
)

const standInSettings = "clientID: app\ninsecure: true\nauthorize: http://login.example/a\ntoken: http://login.svc:8080/t\napi: http://login.svc:8080\n"

// Catches: sign-in with GitHub where it doesn't check the port, so that another program of the machine gets the code.
func TestNoLoopbackAddressForARealProvider(t *testing.T) {
	refused := func(settings, address string) {
		t.Helper()
		_, err := Read(files(t, settings+"address: '"+address+"'\n", "s"))
		if err == nil || !strings.Contains(err.Error(), "any port of this machine") {
			t.Errorf("%s with %s: %v", address, settings, err)
		}
	}
	for _, address := range []string{"https://127.0.0.1:18091", "https://127.1.2.3", "https://[::1]:18091", "https://localhost:18091", "https://LOCALHOST.:18091",
		"https://127.1", "https://2130706433", "https://0x7f.0.0.1", "https://[::ffff:127.0.0.1]", "https://0.0.0.0"} {
		refused("clientID: app\n", address)
		refused("clientID: app\ninsecure: true\n", address)
	}
	refused("clientID: app\ninsecure: true\n", "http://127.0.0.1:18091")
	// One address of the provider with https is a provider that isn't the stand-in.
	refused("clientID: app\ninsecure: true\nauthorize: http://p.example/a\ntoken: https://p.example/t\napi: http://p.example\n", "http://127.0.0.1:18091")
	read(t, "clientID: app\naddress: https://ploceus.example\n", "s")
	read(t, "clientID: app\ninsecure: true\naddress: http://ui.ploceus.localhost:18088/\n", "s")
	read(t, standInSettings+"address: http://127.0.0.1:18091\n", "s")
	for _, address := range []string{"https://ex ample", "https://ｌｏｃａｌｈｏｓｔ", "https://a.example/page", "https://u@a.example", "ftp://a.example", "a.example"} {
		if _, err := Read(files(t, "clientID: app\naddress: '"+address+"'\n", "s")); err == nil {
			t.Errorf("%s is an address", address)
		}
	}
}

// Catches: a session over plain http on a network, also with insecure: true, or a page of this machine that loses it.
func TestPlainHTTPOnlyStaysOnThisMachine(t *testing.T) {
	const settings = "clientID: app\ninsecure: true\nauthorize: http://p.example/a\ntoken: http://p.example/t\napi: http://p.example\n"
	for _, address := range []string{"http://127.0.0.1:18091", "http://127.0.0.2", "http://[::1]:18091", "http://localhost", "http://ui.ploceus.localhost:18088"} {
		read(t, settings+"address: '"+address+"'\n", "s")
	}
	for _, address := range []string{"http://ploceus.example", "http://192.0.2.7", "http://127.1", "http://3232235777", "http://0.0.0.0", "http://localhost.example", "http://xlocalhost", "http://localhost.."} {
		if _, err := Read(files(t, settings+"address: '"+address+"'\n", "s")); err == nil || !strings.HasPrefix(err.Error(), "sign-in is off: ") || address != "http://localhost.." && !strings.Contains(err.Error(), "ends on .localhost") {
			t.Errorf("%s: %v", address, err)
		}
	}
}

// Catches: an address of this machine taken for a name, which only a proxy could serve, or the reverse.
func TestWhichAddressIsNamed(t *testing.T) {
	for address, named := range map[string]bool{
		"http://127.0.0.1:18091": false, "http://localhost": false, "http://[::1]:18091": false,
		"https://ploceus.example": true, "http://ui.ploceus.localhost:18088": true, "https://192.0.2.7": true,
	} {
		if (Settings{Address: address}).Named() != named {
			t.Error(address)
		}
	}
}

// Catches: settings that are wrong and open sign-in all the same, or one that takes a stranger for a person of github.com.
func TestWrongSettingsKeepSignInOff(t *testing.T) {
	const good = "clientID: app\naddress: https://ploceus.example\n"
	for name, c := range map[string]struct{ settings, secret, said string }{
		"no client":            {"address: https://ploceus.example\n", "s", "clientID and address"},
		"no address":           {"clientID: app\n", "s", "clientID and address"},
		"empty":                {"{}\n", "s", "clientID and address"},
		"no secret":            {good, "\n", "Secret ploceus-login"},
		"an unknown field":     {good + "tenant: a\n", "s", "can't be read"},
		"http":                 {"clientID: app\naddress: http://ploceus.example\n", "s", "insecure: true"},
		"http of a provider":   {good + "authorize: http://p.example/a\ntoken: https://p.example/t\napi: https://p.example\n", "s", "insecure: true"},
		"only an api":          {good + "api: https://p.example\n", "s", "go with authorize"},
		"only a token":         {good + "token: https://p.example/t\n", "s", "go with authorize"},
		"no api":               {good + "authorize: https://p.example/a\ntoken: https://p.example/t\n", "s", "is not an address"},
		"another api":          {good + "authorize: https://github.com/login/oauth/authorize\napi: https://p.example\n", "s", "leave token and api out"},
		"another token":        {good + "authorize: https://GitHub.com.:443/x\ntoken: https://p.example/t\n", "s", "leave token and api out"},
		"github without https": {good + "insecure: true\nauthorize: http://github.com/login/oauth/authorize\n", "s", "with https"},
		"an organisation":      {good + "organisations: [a/b]\n", "s", "organisation"},
		"no host":              {good + "authorize: https://p.example/a\ntoken: https:///t\napi: https://p.example\n", "s", "not an address"},
		"not an address":       {good + "authorize: 'https://[/a'\n", "s", "not an address"},
	} {
		if _, err := Read(files(t, c.settings, c.secret)); err == nil || !strings.Contains(err.Error(), c.said) || !strings.HasPrefix(err.Error(), "sign-in is off: ") {
			t.Errorf("%s: %v", name, err)
		}
	}
	a, b := files(t, good, "s")
	if _, err := Read(a+"-gone", b); err == nil || !strings.Contains(err.Error(), "no settings") {
		t.Error(err)
	}
	if _, err := Read(a, b+"-gone"); err == nil || !strings.Contains(err.Error(), "Secret ploceus-login") {
		t.Error(err)
	}
	if _, err := (Settings{}).Provider(); err == nil {
		t.Error("a provider without settings")
	}
}

// Catches: people of an installation that become strangers, because the address is written another way, or a page that
// is told to be at another address than the browser names.
func TestWhatFollowsFromTheSettings(t *testing.T) {
	s := read(t, "clientID: app\naddress: https://Ploceus.Example:443/\n", " s\n")
	if s.Issuer != "https://github.com" || s.Token != "https://github.com/login/oauth/access_token" || s.API != "https://api.github.com" ||
		s.Host() != "ploceus.example" || s.redirect() != "https://ploceus.example/" || s.Secret != "s" {
		t.Errorf("%+v %s %s", s, s.Host(), s.redirect())
	}
	key := NewKey()
	at := provider(s).SignInURL(key)
	if !strings.HasPrefix(at, "https://github.com/login/oauth/authorize?") || !strings.Contains(at, "redirect_uri=https%3A%2F%2Fploceus.example%2F&") ||
		strings.Contains(at, key) || strings.Contains(at, "scope") {
		t.Error(at)
	}
}
