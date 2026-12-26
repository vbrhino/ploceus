package people

// Signing in on a command line: a signed-in page grants a code, the command trades the code and its secret for a
// session of its own, and that session for keys of Kubernetes.

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

const (
	forCode     = "code"     // waits for a command, and is no session
	forTerminal = "terminal" // the session of a command
	codeLife    = time.Minute
	keyLife     = "1h" // the policy of the API server refuses a longer one
)

var (
	// ErrBadCode is a code that is wrong, over, used or of another challenge: who tries isn't told which.
	ErrBadCode = errors.New("this code is no longer good, or it belongs to another terminal; run ploceus login again")
	// ErrNotPage is who isn't a signed-in page and asks for a code.
	ErrNotPage = errors.New("say yes on the page, in a browser")
	// ErrNotTerminal is who isn't a terminal and asks for a key.
	ErrNotTerminal = errors.New("a key is for a terminal: run ploceus login")
	// ErrSessionOver is a session that ended meanwhile.
	ErrSessionOver = errors.New("sign in first")
)

// Challenge is what a command shows of its secret: the page gets this, the secret never leaves the command.
func Challenge(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:])
}

// Grant gives a code to the page whose session the token is. It is good for a minute, and only with the secret of the
// challenge. One waits at a time.
func Grant(ctx context.Context, k kube.Cluster, issuer, token, challenge string, now time.Time) (string, error) {
	key, _, _ := strings.Cut(token, ".")
	code := newToken(key)
	err := Change(ctx, k, For(key), func(d Directory) ([]Write, error) {
		p, s, ok := d.session(issuer, token, now)
		switch {
		case !ok:
			return nil, ErrSessionOver
		case s.For != "":
			return nil, ErrNotPage
		case p.State != Approved:
			return nil, NotApproved{p.State, p.Decided}
		}
		sessions := slices.DeleteFunc(slices.Clone(p.Sessions), func(s Session) bool { return s.For == forCode })
		write, err := p.keep(now, append(sessions, Session{Hash: hashOf(code), Until: now.Add(codeLife).UTC(), For: forCode, Challenge: challenge}))
		return []Write{write}, err
	})
	if err != nil {
		return "", err
	}
	return code, nil
}

// redeemable is the person whose code this is, when the secret is that of its challenge.
func (d Directory) redeemable(issuer, code, secret string, now time.Time) (Person, error) {
	p, s, ok := d.session(issuer, code, now)
	if !ok || s.For != forCode || subtle.ConstantTimeCompare([]byte(s.Challenge), []byte(Challenge(secret))) != 1 || p.State != Approved {
		return Person{}, ErrBadCode
	}
	if !d.HasAdmin(issuer) {
		return Person{}, ErrNoAdmin
	}
	return p, nil
}

// Redeem puts the session of a terminal in the place of a code, and gives its token, the name of the person and how
// long the session lasts, in seconds. A wrong secret changes nothing.
func Redeem(ctx context.Context, k kube.Cluster, issuer, code, secret string, now time.Time) (token, login string, seconds int, err error) {
	key, _, _ := strings.Cut(code, ".")
	token = newToken(key)
	err = Change(ctx, k, For(key), func(d Directory) ([]Write, error) {
		p, err := d.redeemable(issuer, code, secret, now)
		if err != nil {
			return nil, err
		}
		login = p.Login
		hash := hashOf(code)
		sessions := slices.DeleteFunc(slices.Clone(p.Sessions), func(s Session) bool { return s.Hash == hash })
		write, err := p.keep(now, append(sessions, Session{Hash: hashOf(token), Until: now.Add(sessionLife).UTC(), For: forTerminal}))
		return []Write{write}, err
	})
	if err != nil {
		return "", "", 0, err
	}
	return token, login, int(sessionLife / time.Second), nil
}

// IssueKey gives a key of Kubernetes of an hour to the terminal whose session the token is, and its seconds as the API
// server answers them. It is made under the lock of the people: a block waits for it and then removes the account, or
// is first and the key is refused.
func IssueKey(ctx context.Context, k kube.Cluster, issuer, token string, now time.Time) (key string, seconds int, err error) {
	owner, _, _ := strings.Cut(token, ".")
	err = Hold(ctx, k, For(owner), func(d Directory) error {
		p, err := d.keyHolder(issuer, token, now)
		if err != nil {
			return err
		}
		key, seconds, err = newKey(k.In(Namespace), "person-"+p.Key)
		return err
	})
	return key, seconds, err
}

// keyHolder is the person whose terminal the token is of, when they may have a key.
func (d Directory) keyHolder(issuer, token string, now time.Time) (Person, error) {
	p, s, ok := d.session(issuer, token, now)
	switch {
	case !ok:
		return Person{}, ErrSessionOver
	case s.For != forTerminal:
		return Person{}, ErrNotTerminal
	case p.State != Approved:
		return Person{}, NotApproved{p.State, p.Decided}
	}
	return p, nil
}

// newKey asks for a token of the account, which is made when it isn't there yet.
func newKey(k kube.Cluster, account string) (string, int, error) {
	ask := func() (string, error) {
		return k.Run(nil, "create", "token", account, "--duration="+keyLife, "-o", "json")
	}
	// kubectl says these two in its own words, without the "(NotFound)" of the server. Both name the account, so that
	// nothing else that isn't found, such as the namespace, counts.
	named := func(err error, what string) bool {
		return err != nil && strings.Contains(err.Error(), `serviceaccounts "`+account+`" `+what)
	}
	out, err := ask()
	if named(err, "not found") {
		if _, err = k.Run(nil, "create", "serviceaccount", account); err != nil && !named(err, "already exists") {
			return "", 0, err
		}
		out, err = ask()
	}
	if err != nil {
		return "", 0, err
	}
	var answer struct {
		Spec   struct{ ExpirationSeconds int }
		Status struct{ Token string }
	}
	if err := json.Unmarshal([]byte(out), &answer); err != nil || answer.Status.Token == "" || answer.Spec.ExpirationSeconds <= 0 {
		return "", 0, errors.New("the answer of kubectl create token has no key") // never with the answer: it holds the key
	}
	return answer.Status.Token, answer.Spec.ExpirationSeconds, nil
}

// KeyStays is a block or a logout that is written, while the account that holds the keys of the person isn't removed.
type KeyStays struct {
	Account string
	Why     error // what the cluster said
}

func (e KeyStays) Error() string {
	return "the account " + e.Account + " of " + Namespace + " isn't removed: " + e.Why.Error()
}

// accountGone is the write that ends every key of a person: their account goes, and its tokens with it.
func accountGone(key string) Write { return Write{Name: AccountOf(key), account: true} }

// AccountOf is the name of the account of the person with this key, whose tokens are their keys for Kubernetes.
func AccountOf(key string) string { return "person-" + key }

// KeyOf is the key of whom the account is; ok is false for an account that isn't one of a person, such as of an
// invitation.
func KeyOf(account string) (key string, ok bool) {
	key, ok = strings.CutPrefix(account, "person-")
	return key, ok && IsKey(key)
}

// RemoveAccount ends every key of a person. k talks to the cluster; the namespace is that of the people.
func RemoveAccount(k kube.Cluster, account string) error {
	return removeAccount(k.In(Namespace), account)
}

// removeAccount tries twice, once when the call got no answer in time. One that isn't there is done.
func removeAccount(k kube.Cluster, name string) (err error) {
	for range 2 {
		_, err = k.Run(nil, "delete", "--raw", "/api/v1/namespaces/"+Namespace+"/serviceaccounts/"+name)
		if err == nil || strings.Contains(err.Error(), "(NotFound)") {
			return nil
		}
		if kube.TimedOut(err) {
			break
		}
	}
	return err
}
