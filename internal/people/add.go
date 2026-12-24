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

// subjectOf is what --id says of an account: at GitHub its number, at another provider the text that it calls sub.
func subjectOf(issuer, id string) (string, error) {
	if issuer == GitHub {
		// Base 10, and written again: 010 is account 10, not another person.
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil || n <= 0 {
			return "", fmt.Errorf("--id is the number of the account, not %q", id)
		}
		return strconv.FormatInt(n, 10), nil
	}
	if len(id) > 255 || strings.TrimSpace(id) != id || strings.ContainsFunc(id, func(r rune) bool { return r < ' ' || r > '~' }) {
		return "", fmt.Errorf("--id is the sub of the account, not %q: at most 255 printable ASCII characters, without a space at either end", id)
	}
	return id, nil
}

func lookup(ctx context.Context, client *http.Client, api, name string) (Account, error) {
	if !loginPattern.MatchString(name) { // it goes in an address
		return Account{}, fmt.Errorf("%q is not a name at GitHub", name)
	}
	failed := func(why any) error {
		return fmt.Errorf("can't look up %s; give the number with --id (%v)", name, why)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", api+"/users/"+name, nil)
	if err != nil {
		return Account{}, failed(err)
	}
	res, err := client.Do(req)
	if err != nil {
		return Account{}, failed(err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return Account{}, fmt.Errorf("GitHub has no account %s", name)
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
	err = Change(k, func(d Directory) ([]Write, error) {
		writes, err := planAdd(d, a, admin, now.UTC().Format(time.RFC3339))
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

// planAdd writes the person first: stopped there, that is somebody who may come in and no admin.
func planAdd(d Directory, a Account, admin bool, now string) ([]Write, error) {
	key := Key(a.Issuer, a.Subject)
	old, known := d.People[key]
	person := Write{Name: "person-" + key, Kind: kindPerson, version: old.version,
		Fields: map[string]string{"login": a.Login, "state": Approved, "decided": now, "by": installation}}
	var writes []Write
	if old.State != Approved { // a role that was left behind counts again with the approval
		writes = d.leave(key, "")
	}
	switch {
	case !known:
		person.Fields["issuer"], person.Fields["subject"] = a.Issuer, a.Subject
		writes = append(writes, person)
	case old.State == Waiting, old.State == Refused:
		if old.State == Refused { // one that was set with kubectl can have kept its sessions
			person.Null = []string{"sessions"}
		}
		writes = append(writes, person)
	case old.State == Approved:
		if old.Login != a.Login { // renamed at the provider: the number decides, the name is what is shown
			person.Fields = map[string]string{"login": a.Login}
			writes = append(writes, person)
		}
	case old.State == Blocked:
		return nil, fmt.Errorf("%s is blocked since %s; unblock first: a global admin does that on the page, under \"Waiting\"", a.Login, cmp.Or(kube.OneLine(old.Decided, 40), "an unknown time"))
	default: // a mistyped block
		return nil, fmt.Errorf("%s has the state %q in configmap %s of %s, which means nothing; correct it first", a.Login, old.State, person.Name, Namespace)
	}
	_, is := d.grants[key]
	if is && !admin && old.State != Approved { // an entry that was left behind counts again with the approval
		return nil, fmt.Errorf("%s is still named a global admin in configmap %s of %s: add --admin if that is meant, or remove the entry %q there first",
			a.Login, kindAdmins, Namespace, key)
	}
	if admin && !is {
		grant, err := json.Marshal(map[string]string{"by": installation, "at": now})
		if err != nil {
			return nil, err
		}
		writes = append(writes, Write{Name: kindAdmins, Kind: kindAdmins, version: d.adminsVersion, Fields: map[string]string{key: string(grant)}})
	}
	return writes, nil
}
