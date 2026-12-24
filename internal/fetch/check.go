package fetch

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

var (
	refPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/+#@-]{0,199}$`)
	commitPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	shortPattern  = regexp.MustCompile(`^[0-9a-f]{4,39}$`)
)

// CheckAddress refuses every address but that of a repository on the web, without a password in it; http only when
// insecure. What it says never repeats the address, which can hold one.
func CheckAddress(address string, insecure bool) error {
	u, err := url.Parse(address)
	switch {
	case err != nil || strings.ContainsFunc(address, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }):
		return errors.New("the address of the repository can't be read")
	case u.Scheme != "https" && (u.Scheme != "http" || !insecure):
		return errors.New("the address of the repository starts with https://, or with http:// when that is allowed: insecure: true in the catalog, --insecure for fetch")
	case u.User != nil:
		return errors.New("the address of the repository holds no user or password: a key goes in a Secret")
	case strings.ContainsAny(address, "?#"):
		return errors.New("the address of the repository has no ? or #")
	case u.Hostname() == "" || strings.HasPrefix(u.Hostname(), "-"):
		return errors.New("the address of the repository names no server")
	}
	return nil
}

// CheckRef refuses what is no branch or commit, so that text of a request never becomes an option of git.
func CheckRef(ref string) error {
	if !refPattern.MatchString(ref) || strings.Contains(ref, "..") || strings.Contains(ref, "//") || strings.HasSuffix(ref, ".lock") {
		return errors.New("a branch or commit starts with a letter or digit, holds only letters, digits and . _ / + # @ -, at most 200, without .. or // and not ending in .lock")
	}
	return nil
}
