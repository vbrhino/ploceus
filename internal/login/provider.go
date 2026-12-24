// Package login is who somebody is: the settings of sign-in, and the provider that proves it. What they may do is in
// internal/people.
package login

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
)

// Provider proves who somebody is. It knows nothing about rights.
type Provider interface {
	// SignInURL is where the browser goes. The key stays with that browser: without it the way back is worth nothing.
	SignInURL(key string) string
	Identify(ctx context.Context, code, state, key string) (Identity, error)
}

// Identity is an account of a provider.
type Identity struct{ Issuer, Subject, Login string }

// Refused is why a sign-in isn't accepted, in words for who tries; every other error is a failure to find out. Neither
// holds what the provider answered.
type Refused string

func (r Refused) Error() string { return string(r) }

// started refuses a way back that doesn't fit the key: a link that somebody else made.
func started(state, key string) error {
	if subtle.ConstantTimeCompare([]byte(state), []byte(hash("state:"+key))) != 1 {
		return Refused("this sign-in was started somewhere else; start again")
	}
	return nil
}

// NewKey is 32 random bytes as text: the key of a sign-in.
func NewKey() string {
	var b [32]byte
	_, _ = rand.Read(b[:]) // it never fails
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func hash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
