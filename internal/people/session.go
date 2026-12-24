package people

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

const (
	sessionLife = 12 * time.Hour // not extended: who may no longer sign in is out within a day
	maxSessions = 10             // of one person; the oldest goes
)

// Session is one sign-in as the object of a person holds it: the hash of the token, never the token.
type Session struct {
	Hash  string    `json:"hash"`
	Until time.Time `json:"until"`
}

var (
	// ErrNoAdmin closes the installation until it has one: between the installation and the first admin nobody gets in.
	ErrNoAdmin = errors.New("no admin has been named yet")
	// ErrNotApproved is who is unknown here, or may not come in.
	ErrNotApproved = errors.New("this account isn't approved")
)

func hashOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// HasAdmin says whether an approved global admin of this provider is named. Those of another one can't sign in.
func (d Directory) HasAdmin(issuer string) bool {
	for key := range d.Admins {
		if d.People[key].Issuer == issuer {
			return true
		}
	}
	return false
}

// Who is the person whose session the token is, in any state.
func (d Directory) Who(issuer, token string, now time.Time) (Person, bool) {
	key, _, _ := strings.Cut(token, ".")
	p, known := d.People[key]
	if !known || p.Issuer != issuer {
		return Person{}, false
	}
	hash := []byte(hashOf(token))
	for _, s := range p.Sessions {
		if subtle.ConstantTimeCompare([]byte(s.Hash), hash) == 1 && now.Before(s.Until) {
			return p, true
		}
	}
	return Person{}, false
}

// NewSession lets in who is approved or waits: it keeps the hash of a new token on their object, with the name they have
// now, and gives the token. Who is unknown starts to wait.
func NewSession(k kube.Cluster, issuer, subject, login string, now time.Time) (string, error) {
	var secret [32]byte
	_, _ = rand.Read(secret[:]) // it never fails
	key := Key(issuer, subject)
	token := key + "." + base64.RawURLEncoding.EncodeToString(secret[:])
	err := Change(k, func(d Directory) ([]Write, error) {
		if !d.HasAdmin(issuer) {
			return nil, ErrNoAdmin
		}
		p, known := d.People[key]
		var request map[string]string
		if !known {
			p = Person{Key: key, Issuer: issuer, Subject: subject}
			var err error
			if request, err = transition(d, p, ask, "", now); err != nil {
				return nil, err
			}
		} else if p.State != Approved && p.State != Waiting {
			return nil, ErrNotApproved
		}
		write, err := p.keep(now, append(p.Sessions, Session{hashOf(token), now.Add(sessionLife).UTC()}))
		maps.Copy(write.Fields, request)
		write.Fields["login"] = shown(login)
		return []Write{write}, err
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// SignOut ends the session of a token; the others of that person go on.
func SignOut(k kube.Cluster, token string, now time.Time) error {
	key, _, _ := strings.Cut(token, ".")
	hash := hashOf(token)
	return Change(k, func(d Directory) ([]Write, error) {
		p, known := d.People[key]
		rest := slices.DeleteFunc(slices.Clone(p.Sessions), func(s Session) bool { return s.Hash == hash })
		if !known || len(rest) == len(p.Sessions) {
			return nil, nil
		}
		write, err := p.keep(now, rest)
		return []Write{write}, err
	})
}

// keep is the write of these sessions: those that ended go at each one.
func (p Person) keep(now time.Time, sessions []Session) (Write, error) {
	sessions = slices.DeleteFunc(slices.Clone(sessions), func(s Session) bool { return !now.Before(s.Until) })
	sessions = sessions[max(0, len(sessions)-maxSessions):]
	raw, err := json.Marshal(sessions)
	return Write{Name: "person-" + p.Key, Kind: kindPerson, version: p.version, Fields: map[string]string{"sessions": string(raw)}}, err
}
