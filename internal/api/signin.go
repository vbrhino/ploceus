package api

// Signing in to the server, and the door in front of its table. A laptop has neither: whoever reaches it is its person.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/people"
)

// Access is who of the server may use a route. The zero value is the strictest: a new row is closed by itself.
type Access int

const (
	Approved Access = iota
	SignedIn        // with a session, approved or not
	Anybody
)

// picksAtOnce is how many of those who wait write their choice of a team at once.
const picksAtOnce = 4

// door says who asks, and whether somebody of that standing may use a route. With a refusal it gives the person when
// they are known, for the log.
func (s *Service) door(r *http.Request, need Access) (Person, error) {
	if s.Laptop != nil || need == Anybody {
		return Person{Actor: people.Actor{Admin: s.Laptop != nil}}, nil
	}
	settings, err := s.settings()
	if err != nil {
		return Person{}, err
	}
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	signIn := Problem{http.StatusUnauthorized, "sign in first"}
	if !bearer || token == "" {
		return Person{}, signIn
	}
	d, err := s.directory()
	if err != nil {
		return Person{}, err
	}
	p, known := d.Who(settings.Issuer, token, time.Now())
	if !known {
		return Person{}, signIn
	}
	if !d.HasAdmin(settings.Issuer) {
		return Person{}, noAdmin(settings.Issuer)
	}
	who := Person{Key: p.Key, Login: p.Login, Actor: d.Actor(p.Key, settings.Issuer)}
	if p.State != people.Approved {
		who.State, who.Since = p.State, p.Asked
	}
	if need == Approved && p.State != people.Approved {
		return who, Problem{http.StatusForbidden, notApproved}
	}
	return who, nil
}

const notApproved = "you aren't approved for this installation; ask an admin"

// noAdmin says what who installs runs. Only GitHub can be asked for the number of a name.
func noAdmin(issuer string) error {
	command := "ploceus people add <name>"
	if issuer != people.GitHub {
		command += " --id <number or sub> --issuer " + quoted(issuer)
	}
	return Problem{http.StatusServiceUnavailable, "No admin has been named yet: " + command + " --admin"}
}

// quoted is for a shell, where the words of a provider end up.
func quoted(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// firstAdmin says what who installs runs after a sign-in of their own, with the name and the sub of the provider.
func firstAdmin(who login.Identity, issuer string) error {
	return Problem{http.StatusServiceUnavailable, "No admin has been named yet: ploceus people add " + quoted(who.Login) +
		" --id " + quoted(who.Subject) + " --issuer " + quoted(issuer) + " --admin"}
}

// Address is the address of the page as the settings have it now, and whether it is one of a name. Without settings it
// isn't known which it is: the error is for who asks, and why is for the output.
func (s *Service) Address() (host string, named bool, err error) {
	settings, err := s.settings()
	if err != nil {
		s.repeating("the page answers nobody", err) // anybody can cause it
		return "", false, Problem{http.StatusServiceUnavailable, "sign-in is off; an admin looks at the output of the server"}
	}
	return settings.Host(), settings.Named(), nil
}

// settings are those of sign-in; without them the server is closed.
func (s *Service) settings() (login.Settings, error) {
	if s.People == nil || s.Login == nil {
		return login.Settings{}, Problem{http.StatusServiceUnavailable, "sign-in is off: this server has none"}
	}
	settings, err := s.Login()
	if err != nil {
		return login.Settings{}, Problem{http.StatusServiceUnavailable, err.Error()}
	}
	return settings, nil
}

// directory is who may sign in. Why it can't be read is for who reads the output of the server, not for a stranger.
func (s *Service) directory() (people.Directory, error) {
	d, err := s.People.Read()
	if err != nil {
		s.repeating("the people can't be read", err)
		return d, Problem{http.StatusServiceUnavailable, "who may sign in can't be read; try again"}
	}
	return d, nil
}

// repeating tells the output what strangers can cause over and over: the first ten in a minute, then how many more.
func (s *Service) repeating(what string, err error) {
	out := os.Stderr // the number comes a minute later, from a timer
	s.repeats.Do(what, func() { fmt.Fprintln(out, what+":", err) }, func(more int) {
		fmt.Fprintf(out, "%s: %d more times within the minute\n", what, more)
	})
}

func (s *Service) note(action, outcome, name, key string) {
	if s.Audit != nil {
		s.Audit.Note(audit.Entry{Who: name, ID: key, Checked: key != "", Action: action, Outcome: outcome})
	}
}

// SignIn is where to sign in, and the key that only this browser has.
type SignIn struct {
	URL string `json:"url"`
	Key string `json:"key"`
}

type inSession struct {
	Code  string `json:"code" doc:"from the provider"`
	State string `json:"state" doc:"from the provider"`
	Key   string `json:"key" doc:"from the start of the sign-in"`
}

// Session is what the browser keeps and sends with each request.
type Session struct {
	Session string `json:"session"`
}

// Me is who is signed in.
type Me struct {
	Login string   `json:"login" doc:"empty on your own machine"`
	State string   `json:"state,omitempty" doc:"of who isn't approved, such as waiting; who is waiting may only ask this, pick a team and sign out"`
	Since string   `json:"since,omitempty" doc:"when they asked to be let in"`
	Team  string   `json:"team,omitempty" doc:"of who is waiting, the team that they ask for"`
	Teams []string `json:"teams,omitempty" doc:"of who is waiting and of a global admin every team, of who is approved those they are in; nothing for anybody else"`
	Admin bool     `json:"admin,omitempty" doc:"a global admin"`
	// What the role gives, so also for a global admin only the teams where they have it.
	AdminOf []string `json:"adminOf,omitempty" doc:"of who is approved, the teams that they are an admin of"`
}

// onlyHere refuses what a laptop has no use for.
func (s *Service) onlyHere() error {
	if s.Laptop != nil {
		return Problem{http.StatusConflict, "there is no sign-in on your own machine"}
	}
	return nil
}

func (s *Service) signIn(ctx context.Context, _ None) (SignIn, error) {
	if err := s.onlyHere(); err != nil {
		return SignIn{}, err
	}
	settings, err := s.settings()
	if err != nil {
		return SignIn{}, err
	}
	// The provider sends the browser to the address of the settings and nowhere else, and what the page keeps there it
	// doesn't have anywhere else.
	if a, _ := ctx.Value(askedKey{}).(asked); !strings.EqualFold(a.host, settings.Host()) {
		return SignIn{}, Problem{http.StatusConflict, "sign in at " + settings.Address}
	}
	d, err := s.directory()
	if err != nil {
		return SignIn{}, err
	}
	// An OpenID Connect provider can give a sub that only this application sees: who installs learns it by signing in.
	if settings.OpenID == "" && !d.HasAdmin(settings.Issuer) {
		return SignIn{}, noAdmin(settings.Issuer)
	}
	provider, err := settings.Provider()
	if err != nil {
		return SignIn{}, err
	}
	key := login.NewKey()
	s.note("login", "asked", "", "")
	return SignIn{provider.SignInURL(key), key}, nil
}

func (s *Service) newSession(ctx context.Context, in inSession) (Session, error) {
	if err := s.onlyHere(); err != nil {
		return Session{}, err
	}
	settings, err := s.settings()
	if err != nil {
		return Session{}, err
	}
	provider, err := settings.Provider()
	if err != nil {
		return Session{}, err
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	who, err := s.signIns.identify(ctx, a.place, provider, in)
	if errors.As(err, new(Problem)) {
		return Session{}, err
	}
	if err != nil {
		s.note("session", "failed", "", "")
		var refused login.Refused
		if errors.As(err, &refused) {
			return Session{}, Problem{http.StatusForbidden, err.Error()}
		}
		return Session{}, err
	}
	key := people.Key(who.Issuer, who.Subject)
	token, err := s.openSession(ctx, who)
	var denied people.NotApproved
	switch {
	case errors.Is(err, people.ErrNoAdmin) && settings.OpenID != "":
		return Session{}, firstAdmin(who, settings.Issuer)
	case errors.Is(err, people.ErrBusy):
		return Session{}, tooMany
	case isUnanswered(err):
		return Session{}, err
	case errors.Is(err, people.ErrNoAdmin):
		return Session{}, noAdmin(settings.Issuer)
	case errors.Is(err, people.ErrFull):
		s.note("session", "refused", who.Login, key)
		return Session{}, Problem{http.StatusServiceUnavailable, "Too many people are waiting. Ask an admin to look at the requests."}
	case errors.As(err, &denied):
		s.note("session", "refused", who.Login, key)
		return Session{}, Problem{http.StatusForbidden, noAccess(denied)}
	case err != nil:
		s.note("session", "failed", who.Login, key)
		s.repeating("a session can't be written", err)
		return Session{}, Problem{http.StatusServiceUnavailable, "the sign-in can't be written down; try again"}
	}
	s.note("session", "done", who.Login, key)
	return Session{token}, nil
}

// openSession writes a session. A first one is a request to be let in, which is written down like every change: before it
// happens. Who finds the list full isn't, so that strangers can't push the rest out of the log.
func (s *Service) openSession(ctx context.Context, who login.Identity) (string, error) {
	// Whether it is a request is decided on what was just read, never on the directory that is kept.
	token, err := s.People.NewSession(ctx, who.Issuer, who.Subject, who.Login, false, time.Now())
	if !errors.Is(err, people.ErrRequest) {
		if !inTime(err) {
			err = notAnswered(err)
		}
		return token, err
	}
	var log Log = noLog{}
	if s.Audit != nil {
		log = s.Audit
	}
	key := people.Key(who.Issuer, who.Subject)
	e := audit.Entry{Who: who.Login, ID: key, Checked: true, Action: "ask", What: who.Login, Detail: key}
	begun, err := log.Begin(e)
	if err != nil {
		return "", fmt.Errorf("the audit log can't be written: %w", err)
	}
	token, err = s.People.NewSession(ctx, who.Issuer, who.Subject, who.Login, true, time.Now())
	e.Outcome = "done"
	switch {
	case !inTime(err):
		e.Outcome, err = "asked", notAnswered(err)
	case err != nil:
		e.Outcome = "failed"
	}
	log.End(begun, e)
	return token, err
}

// noAccess is all that somebody who is known and not let in is told: no reason, and no name of an admin.
func noAccess(n people.NotApproved) string {
	if n.State != people.Refused {
		return "You have no access"
	}
	on, err := time.Parse(time.RFC3339, n.Decided)
	if err != nil {
		return "Your request was refused"
	}
	return "Your request was refused on " + on.UTC().Format(time.DateOnly)
}

// Ended is what a logout couldn't end.
type Ended struct {
	Left []string `json:"left,omitempty" doc:"what the logout didn't reach"`
}

func (s *Service) signOut(ctx context.Context, _ None) (Ended, error) {
	if err := s.onlyHere(); err != nil {
		return Ended{}, err
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	left, err := keyStays("Your key for Kubernetes works for an hour at most; an admin can end it", s.People.SignOut(ctx, a.token, time.Now()))
	if errors.Is(err, people.ErrBusy) {
		return Ended{}, tooMany
	}
	if isUnanswered(err) {
		return Ended{}, err
	}
	if !inTime(err) {
		return Ended{}, notAnswered(err)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "a session can't be ended:", err)
		return Ended{}, Problem{http.StatusServiceUnavailable, "the session can't be ended; try again"}
	}
	s.note("signout", "done", a.who.Login, a.who.Key)
	return Ended{left}, nil
}

func (s *Service) me(ctx context.Context, _ None) (Me, error) {
	a, _ := ctx.Value(askedKey{}).(asked)
	answer := Me{Login: a.who.Login, State: a.who.State, Since: a.who.Since}
	if s.Laptop != nil {
		return answer, nil
	}
	d, err := s.directory()
	if err != nil {
		return Me{}, err
	}
	answer.Admin = can(ctx, people.RightGlobal, where{}) == nil
	answer.AdminOf = adminOf(a.who.Actor)
	// Who is refused or blocked and kept a session is told no name.
	p := d.People[a.who.Key]
	switch {
	case p.State == people.Waiting:
		answer.Teams, answer.Team = d.TeamNames(), d.Asked(p)
	case answer.Admin:
		answer.Teams = d.TeamNames()
	case p.State == people.Approved:
		for _, name := range d.TeamNames() {
			if d.Teams[name].Roles[p.Key] != "" {
				answer.Teams = append(answer.Teams, name)
			}
		}
	}
	return answer, nil
}

// adminOf are the teams that somebody is an admin of, by name. The actor has no role that doesn't count.
func adminOf(a people.Actor) []string {
	var teams []string
	for _, team := range slices.Sorted(maps.Keys(a.Roles)) {
		if a.Roles[team] == people.TeamAdmin {
			teams = append(teams, team)
		}
	}
	return teams
}

type inPick struct {
	Team string `json:"team" doc:"one of those that GET /api/me names" audit:"team"`
}

// pickTeam isn't written down in the log: a stranger could push the rest out of it. Who waits is a stranger too, so only
// a few picks wait for the lock of the people at once, in places of their own: the sign-ins of others go on.
func (s *Service) pickTeam(ctx context.Context, in inPick) (Empty, error) {
	if err := s.onlyHere(); err != nil {
		return Empty{}, err
	}
	settings, err := s.settings()
	if err != nil {
		return Empty{}, err
	}
	a, _ := ctx.Value(askedKey{}).(asked)
	switch a.who.State {
	case people.Waiting:
	case "":
		return Empty{}, Problem{http.StatusBadRequest, "you are approved already; an admin puts you in a team"}
	default:
		return Empty{}, Problem{http.StatusForbidden, notApproved}
	}
	// Told from what is kept, before a place is taken: one account that waits mustn't take them all.
	d, err := s.directory()
	if err != nil {
		return Empty{}, err
	}
	switch _, exists := d.Teams[in.Team]; {
	case !exists:
		return Empty{}, Problem{http.StatusBadRequest, "there is no such team; pick another one"}
	case d.People[a.who.Key].Team == in.Team:
		return Empty{}, Problem{http.StatusBadRequest, "you ask for team " + in.Team + " already"}
	}
	if _, busy := s.picking.LoadOrStore(a.who.Key, true); busy {
		return Empty{}, Problem{http.StatusServiceUnavailable, "your choice is still being written; try again"}
	}
	defer s.picking.Delete(a.who.Key)
	defer s.picks.Add(-1)
	if s.picks.Add(1) > picksAtOnce {
		return Empty{}, Problem{http.StatusServiceUnavailable, "many are choosing a team at once; try again"}
	}
	if err := written("choice", s.People.PickTeam(ctx, settings.Issuer, a.who.Key, in.Team, time.Now())); err != nil {
		return Empty{}, err
	}
	if s.Audit != nil {
		s.Audit.Note(audit.Entry{Who: a.who.Login, ID: a.who.Key, Checked: true, Action: "team", Team: in.Team, Outcome: "done"})
	}
	return Empty{}, nil
}
