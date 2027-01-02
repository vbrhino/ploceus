package login

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// github signs in with a GitHub App, or with what speaks like it. It asks for no scope.
type github struct{ Settings }

// client follows no redirect: the secret and the code go to the address of the settings and nowhere else.
var client = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (g github) SignInURL(key string) string {
	return g.Authorize + "?" + url.Values{"client_id": {g.ClientID}, "redirect_uri": {g.redirect()}, "state": {hash("state:" + key)},
		"code_challenge": {hash(key)}, "code_challenge_method": {"S256"}}.Encode()
}

// Identify swaps the code for a token of the account, asks who that is, and drops the token.
func (g github) Identify(ctx context.Context, code, state, key string) (Identity, error) {
	if err := started(state, key); err != nil {
		return Identity{}, err
	}
	token, err := g.exchange(ctx, code, key)
	if err != nil {
		return Identity{}, err
	}
	var u struct {
		ID    int64
		Login string
	}
	if status, err := g.ask(ctx, g.API+"/user", token, &u); err != nil || status != http.StatusOK {
		return Identity{}, failed(status, err)
	}
	if u.ID <= 0 {
		return Identity{}, errors.New("the provider gave no account number")
	}
	if err := g.member(ctx, token); err != nil {
		return Identity{}, err
	}
	return Identity{g.Issuer, strconv.FormatInt(u.ID, 10), u.Login}, nil
}

func (g github) exchange(ctx context.Context, code, key string) (string, error) {
	form := url.Values{"client_id": {g.ClientID}, "client_secret": {g.Secret}, "code": {code}, "redirect_uri": {g.redirect()}, "code_verifier": {key}}
	req, err := http.NewRequestWithContext(ctx, "POST", g.Token, strings.NewReader(form.Encode()))
	if err != nil {
		return "", failed(0, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	var t struct {
		AccessToken string `json:"access_token"`
	}
	status, err := do(req, &t)
	if err != nil || status != http.StatusOK {
		return "", failed(status, err)
	}
	if t.AccessToken == "" { // GitHub answers 200 with an error in it
		return "", Refused("the provider refused this sign-in; start again, and if it stays an admin checks the client secret")
	}
	return t.AccessToken, nil
}

// member keeps out who is in none of the organisations, when some are set. An invitation that isn't accepted is none.
// A 403 is no membership either, and it says that an admin has to let the app look, not that the account is elsewhere.
func (g github) member(ctx context.Context, token string) error {
	forbidden := false
	for _, org := range g.Organisations {
		var m struct{ State string }
		status, err := g.ask(ctx, g.API+"/user/memberships/orgs/"+url.PathEscape(org), token, &m)
		switch {
		case err == nil && status == http.StatusOK && m.State == "active":
			return nil
		case err == nil && status == http.StatusForbidden:
			forbidden = true
		case err == nil && (status == http.StatusOK || status == http.StatusNotFound):
		default:
			return failed(status, err)
		}
	}
	if len(g.Organisations) == 0 {
		return nil
	}
	if forbidden {
		return Refused("the provider doesn't let this server see the members of every organisation that may sign in here; an admin installs the GitHub App there, with the permission to read members")
	}
	return Refused("your account is in none of the organisations that may sign in here")
}

func (g github) ask(ctx context.Context, address, token string, into any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	return do(req, into)
}

// do reads an answer of at most 1 MiB; only one with status 200 is read into.
func do(req *http.Request, into any) (int, error) {
	res, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return res.StatusCode, nil
	}
	return res.StatusCode, json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(into)
}

// failed says that the provider couldn't be asked, without its words or those of the error: they can hold anything.
func failed(status int, err error) error {
	switch {
	case status == 0:
		return errors.New("the provider can't be reached; try again")
	case err != nil:
		return errors.New("the answer of the provider can't be read; try again")
	}
	return fmt.Errorf("the provider answers with status %d; try again", status)
}
