package people

import (
	"context"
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
	// For is what it is for: empty the page, else code or terminal.
	For       string                     `json:"for,omitempty"`
	Challenge string                     `json:"challenge,omitempty"` // of a code only
	more      map[string]json.RawMessage // the fields of a newer version, which stay at a change
}

var sessionFields = []string{"hash", "until", "for", "challenge"}

// knownSession is a Session without the two methods below, so JSON asks it and not them again.
type knownSession Session

func (s *Session) UnmarshalJSON(raw []byte) error {
	var k knownSession
	var more map[string]json.RawMessage
	if err := errors.Join(json.Unmarshal(raw, &k), json.Unmarshal(raw, &more)); err != nil {
		return err
	}
	// JSON reads a known field in any case of letters. Written back beside it, the other spelling could win.
	maps.DeleteFunc(more, func(name string, _ json.RawMessage) bool {
		return slices.ContainsFunc(sessionFields, func(known string) bool { return strings.EqualFold(name, known) })
	})
	*s, s.more = Session(k), more
	return nil
}

func (s Session) MarshalJSON() ([]byte, error) {
	raw, err := json.Marshal(knownSession(s))
	if err != nil || len(s.more) == 0 {
		return raw, err
	}
	all := maps.Clone(s.more)
	if err = json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	return json.Marshal(all)
}

var (
	// ErrNoAdmin closes the installation until it has one: between the installation and the first admin nobody gets in.
	ErrNoAdmin = errors.New("no admin has been named yet")
	// ErrNotApproved is who is known here and may not come in. The error is a NotApproved.
	ErrNotApproved = errors.New("this account isn't approved")
	// ErrRequest is a sign-in that would ask to be let in, by a caller that hasn't written that down.
	ErrRequest = errors.New("this sign-in asks to be let in")
)

// NotApproved is the state of who gets no session, and when that was decided.
type NotApproved struct{ State, Decided string }

func (NotApproved) Error() string        { return ErrNotApproved.Error() }
func (NotApproved) Is(target error) bool { return target == ErrNotApproved }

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

// Who is the person whose session the token is, in any state. A code is no session, and neither is what has a purpose
// that isn't known.
func (d Directory) Who(issuer, token string, now time.Time) (Person, bool) {
	p, s, ok := d.session(issuer, token, now)
	if !ok || s.For != "" && s.For != forTerminal {
		return Person{}, false
	}
	return p, true
}

// session is the entry of a token, whatever it is for, and the person whose it is.
func (d Directory) session(issuer, token string, now time.Time) (Person, Session, bool) {
	key, _, _ := strings.Cut(token, ".")
	p, known := d.People[key]
	if !known || p.Issuer != issuer || p.Gone(now) {
		return Person{}, Session{}, false
	}
	hash := []byte(hashOf(token))
	for _, s := range p.Sessions {
		if subtle.ConstantTimeCompare([]byte(s.Hash), hash) == 1 && now.Before(s.Until) {
			return p, s, true
		}
	}
	return Person{}, Session{}, false
}

// newToken is a secret of the person with this key: a session, or a code that becomes one.
func newToken(key string) string {
	var secret [32]byte
	_, _ = rand.Read(secret[:]) // it never fails
	return key + "." + base64.RawURLEncoding.EncodeToString(secret[:])
}

// NewSession lets in who is approved or waits: it keeps the hash of a new token on their object, with the name they have
// now, and gives the token. Who is unknown, or whose request or refusal is gone, starts to wait: only when logged says
// that the caller wrote the request down.
func NewSession(ctx context.Context, k kube.Cluster, issuer, subject, login string, logged bool, now time.Time) (string, error) {
	key := Key(issuer, subject)
	token := newToken(key)
	var gone []removal
	by := For(key)
	if logged { // the request is in the log: it has begun, so who hangs up doesn't end it
		by = Begun(key)
	}
	err := Change(ctx, k, by, func(d Directory) ([]Write, error) {
		gone = nil
		if !d.HasAdmin(issuer) {
			return nil, ErrNoAdmin
		}
		p, known := d.People[key]
		var request map[string]string
		var forgotten []string
		switch {
		case !known || p.Gone(now):
			// The object of one that is gone is written again: removing and making it has a moment with neither.
			p = Person{Key: key, Issuer: issuer, Subject: subject, version: p.version}
			var err error
			if request, err = transition(d, p, ask, "", now); err != nil {
				return nil, err
			}
			if !logged {
				return nil, ErrRequest
			}
			if known {
				forgotten = []string{"decided", "by", "team"}
			}
		case p.State != Approved && p.State != Waiting:
			return nil, NotApproved{p.State, p.Decided}
		}
		write, err := p.keep(now, append(p.Sessions, Session{Hash: hashOf(token), Until: now.Add(sessionLife).UTC()}))
		maps.Copy(write.Fields, request)
		write.Fields["login"], write.Null = shown(login), forgotten
		if request != nil {
			gone = d.expired(key, now)
		}
		return []Write{write}, err
	})
	if err != nil {
		return "", err
	}
	// After the lock is let go: each is a call of its own, and a block mustn't wait for them.
	for _, r := range gone {
		remove(k.In(Namespace), r)
	}
	return token, nil
}

// SignOut ends the session of a token; the others of that person go on. That of a terminal takes the keys of the
// person with it, those of other machines too.
func SignOut(ctx context.Context, k kube.Cluster, token string, now time.Time) error {
	key, _, _ := strings.Cut(token, ".")
	return Change(ctx, k, For(key), func(d Directory) ([]Write, error) {
		p, i := d.kept(token)
		if i < 0 {
			return nil, nil
		}
		write, err := p.keep(now, slices.Delete(slices.Clone(p.Sessions), i, i+1))
		if p.Sessions[i].For == forTerminal {
			return []Write{accountGone(key), write}, err
		}
		return []Write{write}, err
	})
}

// kept is the person that the token names and where their sessions have it, over or not; -1 when nowhere.
func (d Directory) kept(token string) (Person, int) {
	key, _, _ := strings.Cut(token, ".")
	p, hash := d.People[key], hashOf(token)
	return p, slices.IndexFunc(p.Sessions, func(s Session) bool { return s.Hash == hash })
}

// keep is the write of these sessions: those that ended go at each one.
func (p Person) keep(now time.Time, sessions []Session) (Write, error) {
	sessions = slices.DeleteFunc(slices.Clone(sessions), func(s Session) bool { return !now.Before(s.Until) })
	sessions = sessions[max(0, len(sessions)-maxSessions):]
	raw, err := json.Marshal(sessions)
	return Write{Name: "person-" + p.Key, Kind: kindPerson, version: p.version, Fields: map[string]string{"sessions": string(raw)}}, err
}
