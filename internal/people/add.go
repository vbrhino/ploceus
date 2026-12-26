package people

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

const (
	GitHub    = "https://github.com"
	GitHubAPI = "https://api.github.com"
	// installation is who decided, when the command did: it runs with the rights of the cluster.
	installation = "installation"
)

// Account is one of a provider.
type Account struct {
	Issuer, Subject, Login string
	Made                   time.Time // zero: not looked up
}

var loginPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}$`)

var lookupTime = 10 * time.Second

var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// Find gives the account that was meant. With a number nothing is asked; else GitHub, at api, is asked for it.
func Find(api, name, number, issuer string) (Account, error) {
	if shown(name) == "" {
		return Account{}, errors.New("people add needs the name of the account")
	}
	if number == "" {
		if issuer != "" { // a number of GitHub would be kept as one of another provider
			return Account{}, errors.New("--issuer needs --id: only GitHub can be asked for the number")
		}
		ctx, cancel := context.WithTimeout(context.Background(), lookupTime)
		defer cancel()
		return lookup(ctx, http.DefaultClient, api, name)
	}
	issuer, err := Issuer(cmp.Or(issuer, GitHub))
	if err != nil {
		return Account{}, err
	}
	subject, err := subjectOf(issuer, number)
	if err != nil {
		return Account{}, err
	}
	return Account{Issuer: issuer, Subject: subject, Login: shown(name)}, nil
}

// SubRule is what the text is that an OpenID provider calls sub.
const SubRule = "at most 255 printable ASCII characters, without a space at either end"

// Subject is an account as its sign-in keeps it: numbered for GitHub and what speaks like it, else the sub.
func Subject(numbered bool, id string) (string, bool) {
	if numbered {
		// Base 10, and written again: 010 is account 10, not another person.
		n, err := strconv.ParseInt(id, 10, 64)
		return strconv.FormatInt(n, 10), err == nil && n > 0
	}
	return id, len(id) <= 255 && strings.TrimSpace(id) == id && !strings.ContainsFunc(id, func(r rune) bool { return r < ' ' || r > '~' })
}

// subjectOf is what --id says of an account.
func subjectOf(issuer, id string) (string, error) {
	subject, ok := Subject(issuer == GitHub, id)
	switch {
	case ok:
		return subject, nil
	case issuer == GitHub:
		return "", fmt.Errorf("--id is the number of the account, not %q", id)
	}
	return "", fmt.Errorf("--id is the sub of the account, not %q: %s", id, SubRule)
}

// NotLooked is a provider that didn't say which account a name is. Status is that of its answer, 0 without one.
type NotLooked struct {
	Name   string
	Status int
	why    any
}

func (e NotLooked) Error() string {
	return fmt.Sprintf("can't look up %s; give the number with --id (%v)", e.Name, e.why)
}

// LookUp asks the provider at api, which speaks like GitHub, for the account of a name. It stops with ctx.
func LookUp(ctx context.Context, api, issuer, name string) (Account, error) {
	ctx, cancel := context.WithTimeout(ctx, lookupTime)
	defer cancel()
	// The settings name the provider: an answer that sends elsewhere isn't followed, as at a sign-in.
	a, err := lookup(ctx, noRedirect, api, name)
	a.Issuer = issuer
	return a, err
}

func lookup(ctx context.Context, client *http.Client, api, name string) (Account, error) {
	if !loginPattern.MatchString(name) { // it goes in an address
		return Account{}, Denial(fmt.Sprintf("%q is not a name at GitHub", name))
	}
	status := 0
	failed := func(why any) error { return NotLooked{name, status, why} }
	req, err := http.NewRequestWithContext(ctx, "GET", api+"/users/"+name, nil)
	if err != nil {
		return Account{}, failed(err)
	}
	res, err := client.Do(req)
	if err != nil {
		return Account{}, failed(err)
	}
	defer res.Body.Close()
	status = res.StatusCode
	if res.StatusCode == http.StatusNotFound {
		return Account{}, Denial("GitHub has no account " + name)
	}
	if res.StatusCode != http.StatusOK {
		return Account{}, failed(res.Status)
	}
	var u struct {
		ID      int64
		Login   string
		Created time.Time `json:"created_at"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&u); err != nil {
		return Account{}, failed(err)
	}
	if u.ID <= 0 {
		return Account{}, failed("the answer has no account number")
	}
	return Account{Issuer: GitHub, Subject: strconv.FormatInt(u.ID, 10), Login: shown(u.Login), Made: u.Created}, nil
}

// Add lets the person of an account in, as global admin when asked, with the rights of who runs it.
func Add(out io.Writer, k kube.Cluster, a Account, admin, yes bool) error {
	if err := check(a.Issuer, a.Subject); err != nil {
		return err
	}
	made := "the number was given, so the age of the account wasn't looked up"
	if !a.Made.IsZero() {
		made = "account made on " + a.Made.UTC().Format(time.DateOnly)
	}
	fmt.Fprintf(out, "%s, number %s at %s; %s\n", a.Login, a.Subject, a.Issuer, made)
	if !yes {
		return errors.New("nothing is written; check that this is the account you mean, and repeat with --yes")
	}
	now, err := k.Time()
	if err != nil {
		return err
	}
	var done, isAdmin bool
	err = Change(context.Background(), k, Itself, func(d Directory) ([]Write, error) {
		writes, err := planAdd(d, a, addition{by: installation, admin: admin}, now)
		key := Key(a.Issuer, a.Subject)
		isAdmin = admin || d.Admins[key]
		done = d.People[key].State == Approved && (!admin || d.Admins[key])
		return writes, err
	})
	if err != nil {
		return err
	}
	as := "may use this installation"
	if isAdmin {
		as = "is a global admin"
	}
	if done {
		as += " already"
	}
	fmt.Fprintln(out, a.Login, as)
	return nil
}

// Admitted is what letting somebody in by name came to. Role is theirs in the team that was named.
type Admitted struct{ Result, Role string }

// The results of LetIn.
const (
	LetNow  = "let in"
	WasIn   = "in already"
	Renamed = "renamed"
)

// LetIn lets the person of an account in, when who asks, by their key, is a global admin still. A team that is named
// gets them as a member, unless they have a role in it.
func LetIn(ctx context.Context, k kube.Cluster, a Account, team, by string, now time.Time) (Admitted, error) {
	if err := check(a.Issuer, a.Subject); err != nil {
		return Admitted{}, Denial(err.Error())
	}
	var got Admitted
	err := Change(ctx, k, For(by), func(d Directory) ([]Write, error) {
		if !May(d.Actor(by, a.Issuer), RightGlobal, Spot{}) {
			return nil, NoRight(OnlyAdmins)
		}
		key := Key(a.Issuer, a.Subject)
		old := d.People[key]
		got = Admitted{Result: LetNow}
		if old.State == Approved {
			got.Result = WasIn
			if old.Login != a.Login {
				got.Result = Renamed
			}
		}
		if team != "" {
			got.Role = cmp.Or(d.Teams[team].Roles[key], Member)
		}
		return planAdd(d, a, addition{by: by, team: team}, now)
	})
	return got, err
}

// addition is who lets in, by their key or installation, and what else they give.
type addition struct {
	by, team string
	admin    bool
}

// planAdd are the rules of letting somebody in by name, of the command and of the page. The team comes first and the
// right of a global admin last: stopped in between, nobody has more than was asked, and doing it again finishes it.
func planAdd(d Directory, a Account, c addition, now time.Time) ([]Write, error) {
	key := Key(a.Issuer, a.Subject)
	old := d.People[key]
	person, err := d.arrival(a, c.by, now.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	_, is := d.grants[key]
	if is && !c.admin && old.State != Approved { // an entry that was left behind counts again with the approval
		return nil, leftNamed(a.Login, key, c.by)
	}
	writes, err := d.seat(key, c, now)
	if err != nil {
		return nil, err
	}
	if old.State != Approved { // a role that was left behind counts again with the approval
		writes = append(writes, d.leave(key, c.team)...)
	}
	writes = append(writes, person...)
	if c.admin && !is {
		grant, err := d.grant(key, c.by, now.UTC().Format(time.RFC3339))
		if err != nil {
			return nil, err
		}
		writes = append(writes, grant)
	}
	return writes, nil
}

// seat makes them a member of the team that was named.
func (d Directory) seat(key string, c addition, now time.Time) ([]Write, error) {
	if c.team == "" {
		return nil, nil
	}
	t, exists := d.Teams[c.team]
	switch {
	case !exists:
		return nil, Denial("there is no team " + c.team)
	case t.Roles[key] != "": // only who is approved has one
		return nil, nil
	}
	w, err := give(c.team, t, key, Member, c.by, now)
	return []Write{w}, err
}

// leftNamed refuses who would be a global admin again by being let in.
func leftNamed(login, key, by string) error {
	if by == installation {
		return Denial(fmt.Sprintf("%s is still named a global admin in configmap %s of %s: add --admin if that is meant, or remove the entry %q there first",
			login, kindAdmins, Namespace, key))
	}
	return Denial(fmt.Sprintf("%s is still named a global admin in configmap %s of %s, so letting them in would make them one: a cluster admin removes the entry %q there first",
		login, kindAdmins, Namespace, key))
}

// arrival is the write of the person: none when nothing of them changes.
func (d Directory) arrival(a Account, by, at string) ([]Write, error) {
	key := Key(a.Issuer, a.Subject)
	old, known := d.People[key]
	person := Write{Name: "person-" + key, Kind: kindPerson, version: old.version,
		Fields: map[string]string{"login": a.Login, "state": Approved, "decided": at, "by": by}}
	switch {
	case !known:
		person.Fields["issuer"], person.Fields["subject"] = a.Issuer, a.Subject
	case old.State == Waiting:
	case old.State == Refused: // one that was set with kubectl can have kept its sessions
		person.Null = []string{"sessions"}
	case old.State == Approved:
		if old.Login == a.Login {
			return nil, nil
		}
		person.Fields = map[string]string{"login": a.Login} // renamed at the provider: the number decides
	case old.State == Blocked:
		return nil, Denial(fmt.Sprintf("%s is blocked since %s; unblock first: a global admin does that on the page, under \"Waiting\"", a.Login, cmp.Or(kube.OneLine(old.Decided, 40), "an unknown time")))
	default: // a mistyped block
		who := ""
		if by != installation {
			who = "a cluster admin has to "
		}
		return nil, Denial(fmt.Sprintf("%s has the state %q in configmap %s of %s, which means nothing; %scorrect it first", a.Login, old.State, person.Name, Namespace, who))
	}
	return []Write{person}, nil
}
