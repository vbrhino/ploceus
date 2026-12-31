package ui

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/api"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/people"
)

const issuer = "http://login.test"

var pods = netip.MustParsePrefix("10.42.0.0/16")

// server has the page at an address, and bea signed in with bea.Key + ".t".
func server(t *testing.T, address string, named bool, inside ...string) http.Handler {
	t.Helper()
	bea := people.Key(issuer, "1")
	sum := sha256.Sum256([]byte(bea + ".t"))
	directory := people.Directory{Admins: map[string]bool{bea: true}, People: map[string]people.Person{bea: {Key: bea, Issuer: issuer, Login: "bea",
		State: people.Approved, Sessions: []people.Session{{Hash: base64.RawURLEncoding.EncodeToString(sum[:]), Until: time.Now().Add(time.Hour)}}}}}
	var ranges []netip.Prefix
	for _, r := range inside {
		ranges = append(ranges, netip.MustParsePrefix(r))
	}
	pages, err := ClusterHandler(&api.Service{
		People: &people.Cache{Load: func() (people.Directory, error) { return directory, nil }},
		Login: func() (login.Settings, error) {
			return login.Settings{Issuer: issuer, Address: address}, nil
		},
	}, named, pods, ranges...)
	if err != nil {
		t.Fatal(err)
	}
	return pages
}

func send(pages http.Handler, method, path, host string, header http.Header) *httptest.ResponseRecorder {
	body := "{}"
	if path == "/api/session" {
		body = `{"code":"c","state":"s","key":"k"}`
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if method == "GET" {
		req = httptest.NewRequest(method, path, nil)
	}
	req.Host = host
	for name, values := range header {
		req.Header[name] = values
	}
	req.Header.Set("X-Ploceus", "1")
	res := httptest.NewRecorder()
	pages.ServeHTTP(res, req)
	return res
}

func from(lines ...string) http.Header { return http.Header{"X-Forwarded-For": lines} }

// Catches: a named address that answers before the switch is on, or a port-forward that stops working with such settings.
func TestANamedAddressAnswersNobodyWhileSwitchedOff(t *testing.T) {
	pages := server(t, "https://ui.example:8443", false)
	if res := send(pages, "GET", "/", "ui.example:8443", from("203.0.113.7")); res.Code != 403 {
		t.Error("the named host:", res.Code)
	}
	if res := send(pages, "GET", "/", "127.0.0.1:5555", nil); res.Code != 200 {
		t.Error("loopback:", res.Code, res.Body)
	}
	if res := send(pages, "POST", "/api/login", "localhost:5555", nil); res.Code != 409 {
		t.Error("signing in:", res.Code, res.Body)
	}
}

// Catches: a name that DNS rebinding can use, for the page's files as well.
func TestANamedAddressIsOneExactHost(t *testing.T) {
	pages := server(t, "https://ui.example:8443", true)
	for host, status := range map[string]int{
		"ui.example:8443": 200, "UI.Example:8443": 200, "ui.example": 403, "ui.example:443": 403, "a.ui.example:8443": 403,
		"127.0.0.1:8443": 403, "localhost": 403,
	} {
		if res := send(pages, "GET", "/", host, from("203.0.113.7")); res.Code != status {
			t.Error(host, res.Code, res.Body)
		}
	}
}

// Catches: a pod that passes for a person, by a header of its own, another spelling of its address or another family;
// and a person who reads that they are a pod.
func TestWhoCanNotBeToldFromAPodIsRefused(t *testing.T) {
	pages := server(t, "https://ui.example", true)
	const (
		unsaid = "the ingress controller doesn't say where the request comes from; an admin looks at its settings\n"
		untold = "the server can't tell this address from a pod; an admin looks at network.pods\n"
		pod    = "pods can't use this address\n"
	)
	for name, c := range map[string]struct {
		header http.Header
		said   string // empty: let in
	}{
		"a person":                {from("203.0.113.7"), ""},
		"no header":               {nil, unsaid},
		"no address":              {from("unknown"), unsaid},
		"empty":                   {from(""), unsaid},
		"a pod":                   {from("10.42.0.9"), pod},
		"a pod as IPv6":           {from("::ffff:10.42.0.9"), pod},
		"a person as IPv6":        {from("::ffff:203.0.113.7"), ""},
		"another family":          {from("2001:db8::1"), untold},
		"with a zone":             {from("::ffff:10.42.0.9%eth0"), unsaid},
		"the last header counts":  {from("10.42.0.9", "203.0.113.7"), ""},
		"the last header is read": {from("203.0.113.7", "10.42.0.9"), pod},
		"a list, a pod first":     {from("10.42.0.9, 203.0.113.7"), ""},
		"a list, a pod last":      {from("203.0.113.7, 10.42.0.9"), pod},
	} {
		res := send(pages, "GET", "/", "ui.example", c.header)
		if c.said == "" && res.Code != 200 || c.said != "" && (res.Code != 403 || res.Body.String() != c.said) {
			t.Error(name, res.Code, res.Body)
		}
	}
}

// Catches: only the first of the other ranges counting, the range of the pods no longer counting beside them, a
// neighbour of a range that is refused, and an answer that tells the two settings apart.
func TestOtherRangesCountAsInside(t *testing.T) {
	pages := server(t, "https://ui.example", true, "198.51.100.0/28", "10.224.0.0/16", "192.0.2.10/32")
	for sender, refused := range map[string]bool{
		"198.51.100.1": true, "10.224.0.5": true, "192.0.2.10": true, "::ffff:10.224.0.5": true, "10.42.0.9": true,
		"198.51.100.16": false, "10.223.255.255": false, "10.225.0.0": false, "192.0.2.9": false, "192.0.2.11": false,
	} {
		res := send(pages, "GET", "/", "ui.example", from(sender))
		if refused && (res.Code != 403 || res.Body.String() != "pods can't use this address\n") || !refused && res.Code != 200 {
			t.Error(sender, res.Code, res.Body)
		}
	}
}

// Catches: a range of the other family that lets that family be told from a pod.
func TestAnotherRangeDoesNotAddAFamily(t *testing.T) {
	pages := server(t, "https://ui.example", true, "2001:db8:5::/48")
	for _, sender := range []string{"2001:db8:5::1", "2001:db8:6::1"} {
		res := send(pages, "GET", "/", "ui.example", from(sender))
		if res.Code != 403 || res.Body.String() != "the server can't tell this address from a pod; an admin looks at network.pods\n" {
			t.Error(sender, res.Code, res.Body)
		}
	}
}

// Catches: settings that can't be read taken for a loopback address, which lets everybody in as if by a port-forward;
// a page that tells a stranger the reason or repeats what they sent; a bare page; output that strangers can fill; or
// that stops telling an admin while the switch is off.
func TestSettingsThatCantBeReadLetNobodyIn(t *testing.T) {
	broken := func(named bool, reason string) http.Handler {
		pages, err := ClusterHandler(&api.Service{People: &people.Cache{}, Login: func() (login.Settings, error) {
			return login.Settings{}, errors.New("sign-in is off: " + reason)
		}}, named, pods)
		if err != nil {
			t.Fatal(err)
		}
		return pages
	}
	output, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stderr
	os.Stderr = output
	defer func() { os.Stderr = was }()
	page, err := os.ReadFile("off.html")
	if err != nil {
		t.Fatal(err)
	}
	const line = "sign-in is off; an admin looks at the output of the server\n"
	// answered is one request while off: the status, the headers of a page, and the body.
	answered := func(pages http.Handler, method, path, host string, status int, body []byte) {
		t.Helper()
		res := send(pages, method, path, host, from("203.0.113.7"))
		if res.Code != status || !bytes.Equal(res.Body.Bytes(), body) {
			t.Error(method, host, path, res.Code, res.Body)
		}
		for name, value := range map[string]string{"Cache-Control": "no-store", "Content-Security-Policy": "default-src 'self'; frame-ancestors 'none'",
			"Cross-Origin-Opener-Policy": "same-origin", "X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer"} {
			if got := res.Header().Get(name); got != value {
				t.Error(method, path, name, got)
			}
		}
	}
	for _, reason := range []string{"MARK", "OTHER"} {
		pages := broken(true, reason)
		for _, host := range []string{"ui.example", "127.0.0.1:18091", "localhost"} {
			for _, path := range []string{"/", "/?code=MARK"} {
				answered(pages, "GET", path, host, 503, page)
			}
		}
		for _, c := range [][2]string{{"GET", "/app.js"}, {"GET", "/api/place"}, {"POST", "/api/login"}, {"POST", "/"}, {"GET", "/off.html"},
			{"GET", "//style.css"}, {"POST", "/style.css"}, {"GET", "/index.html"}} {
			answered(pages, c[0], c[1], "ui.example", 503, []byte(line))
		}
		if res := send(pages, "GET", "/", "ui.example", nil); res.Header().Get("Content-Type") != "text/html; charset=utf-8" {
			t.Error(res.Header())
		}
		for path, kind := range map[string]string{"/style.css": "text/css; charset=utf-8", "/icon.svg": "image/svg+xml"} {
			file, err := os.ReadFile("static" + path)
			if err != nil {
				t.Fatal(err)
			}
			answered(pages, "GET", path, "ui.example", 200, file)
			if res := send(pages, "GET", path, "ui.example", nil); res.Header().Get("Content-Type") != kind {
				t.Error(path, res.Header())
			}
		}
	}
	printed, err := os.ReadFile(output.Name())
	if err != nil || strings.Count(string(printed), "MARK") != 10 || strings.Count(string(printed), "OTHER") != 10 {
		t.Errorf("many requests, in the output: %v %s", err, printed)
	}
	off := broken(false, "MARK")
	if res := send(off, "GET", "/", "127.0.0.1:5555", nil); res.Code != 200 {
		t.Error("switched off, the page:", res.Code, res.Body)
	}
	if res := send(off, "POST", "/api/login", "localhost", nil); res.Code != 503 || !strings.Contains(res.Body.String(), "MARK") {
		t.Error("switched off, signing in:", res.Code, res.Body)
	}
}

// Catches: a page that doesn't say what is wrong or whom to ask, or offers a sign-in; that the policy of the server keeps from working, that sends what somebody types, or whose link ends at
// the top of the guide.
func TestThePageWhileSignInIsOff(t *testing.T) {
	page, err := os.ReadFile("off.html")
	if err != nil {
		t.Fatal(err)
	}
	if found := regexp.MustCompile(`(?i)<script|<form|<input|<style|\sstyle=|\son[a-z]+=|http-equiv`).FindAll(page, -1); found != nil {
		t.Errorf("%s", found)
	}
	for _, said := range []string{"<h2>Sign-in is off</h2>", "Ask the admin of this cluster."} {
		if !bytes.Contains(page, []byte(said)) {
			t.Error("the page doesn't say", said)
		}
	}
	if found := regexp.MustCompile(`(?i)<button|Sign in</`).Find(page); found != nil {
		t.Errorf("a way to sign in: %s", found)
	}
	guide, err := os.ReadFile("../../docs/guide.md")
	if err != nil {
		t.Fatal(err)
	}
	link := regexp.MustCompile(`href="https://github\.com/vbrhino/ploceus/blob/main/docs/guide\.md#([^"]+)" target="_blank" rel="noopener"`).FindSubmatch(page)
	if link == nil {
		t.Fatal("no link to the guide that opens beside the page")
	}
	headings := regexp.MustCompile(`(?m)^#+ (.+)$`).FindAllSubmatch(guide, -1)
	if !slices.ContainsFunc(headings, func(h [][]byte) bool {
		return strings.ReplaceAll(strings.ToLower(string(h[1])), " ", "-") == string(link[1])
	}) {
		t.Errorf("the guide has no heading for #%s", link[1])
	}
	if res := send(server(t, "http://127.0.0.1:18091", true), "GET", "/off.html", "127.0.0.1:5555", nil); res.Code != 404 {
		t.Error("with sign-in on:", res.Code, res.Body)
	}
}

// Catches: a proxy header that changes something for who reaches the server by a port-forward.
func TestOnALoopbackAddressTheHeaderIsNotRead(t *testing.T) {
	pages := server(t, "http://127.0.0.1:18091", true)
	for _, header := range []http.Header{nil, from("10.42.0.9"), from("nonsense")} {
		if res := send(pages, "GET", "/", "127.0.0.1:5555", header); res.Code != 200 {
			t.Error(header, res.Code, res.Body)
		}
	}
}

// Catches: a range that isn't known, or an address that no range holds, taken as "no pod".
func TestWithoutARangeOrWithAZoneNobodyGetsIn(t *testing.T) {
	for name, c := range map[string]struct {
		pods, sender string
	}{"no range": {"", "2001:db8::1"}, "a zone": {"fd00:42::/56", "fd00:42::9%eth0"}} {
		b := &behindProxy{}
		b.pods, _ = netip.ParsePrefix(c.pods)
		if place, err := b.place(from(c.sender)); err == nil {
			t.Error(name, place)
		}
	}
}

// Catches: the addresses of one machine taken for many places.
func TestAnIPv6PlaceIsItsNetwork(t *testing.T) {
	b := &behindProxy{pods: netip.MustParsePrefix("fd00:42::/56")}
	a, _ := b.place(from("2001:db8:1:2::3"))
	same, _ := b.place(from("2001:db8:1:2:ffff::4"))
	other, err := b.place(from("2001:db8:1:3::3"))
	if err != nil || a != same || a == other {
		t.Error(a, same, other)
	}
}

// Catches: one place that holds every connection, a count that never comes down, or that another place pays for.
func TestOnePlaceHasOnlySoManyRequestsInProgress(t *testing.T) {
	b := &behindProxy{pods: pods, busy: map[string]int{}}
	ask := func(sender string) (func(), error) {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header = from(sender)
		_, done, err := b.admit(r, r.Host)
		return done, err
	}
	var all []func()
	for range 64 {
		done, err := ask("203.0.113.7")
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, done)
	}
	_, err := ask("203.0.113.7")
	var p api.Problem
	if !errors.As(err, &p) || p.Status != 429 || p.Text != "too many requests from this place at once; try again" {
		t.Error("one more:", err)
	}
	if done, err := ask("203.0.113.8"); err != nil {
		t.Error("another place:", err)
	} else {
		done()
	}
	all[0]()
	done, err := ask("203.0.113.7")
	if err != nil {
		t.Fatal("after one ended:", err)
	}
	for _, d := range append(all[1:], done) {
		d()
	}
	if len(b.busy) != 0 {
		t.Error("kept", b.busy)
	}
}

// Catches: requests that are counted and never given back.
func TestARequestThatEndedIsNotCounted(t *testing.T) {
	pages := server(t, "https://ui.example", true)
	for range requestsOfPlace + 1 {
		if res := send(pages, "GET", "/", "ui.example", from("203.0.113.7")); res.Code != 200 {
			t.Fatal(res.Code, res.Body)
		}
	}
}

// Catches: a place that is lost on the way to the sign-in, so that the bad ones of one shut out everybody or nobody.
func TestBadSignInsShutOutTheirPlaceOnly(t *testing.T) {
	pages := server(t, "https://ui.example", true)
	var said string
	signIn := func(sender string) int {
		res := send(pages, "POST", "/api/session", "ui.example", from(sender)) // a way back that nobody started
		said = res.Body.String()
		return res.Code
	}
	for range 20 {
		if status := signIn("203.0.113.7"); status != 403 {
			t.Fatal(status)
		}
	}
	if a := signIn("203.0.113.7"); a != 429 || said != "too many sign-ins from this place failed; try again in a minute\n" {
		t.Error(a, said)
	}
	if b := signIn("203.0.113.8"); b != 403 {
		t.Error("another place:", b, said)
	}
}

// Catches: a session taken from a cookie, which a browser sends along with what another site asks, or one that is set.
func TestACookieNeverCounts(t *testing.T) {
	pages := server(t, "http://127.0.0.1:18091", false)
	token := people.Key(issuer, "1") + ".t"
	if res := send(pages, "GET", "/api/me", "localhost", http.Header{"Authorization": {"Bearer " + token}}); res.Code != 200 {
		t.Fatal("the token itself:", res.Code, res.Body)
	}
	cookie := http.Header{"Cookie": {"session=" + token + "; token=" + token + "; Authorization=Bearer " + token}}
	for _, path := range []string{"/", "/api/me", "/api/place", "/api/environments"} {
		res := send(pages, "GET", path, "localhost", cookie)
		if (path == "/api/me" || path == "/api/environments") && res.Code != 401 {
			t.Error(path, res.Code, res.Body)
		}
		if set := res.Header().Values("Set-Cookie"); set != nil {
			t.Error(path, set)
		}
	}
}
