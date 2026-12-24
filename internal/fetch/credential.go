package fetch

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// helper is what git runs to ask for the key: this program. The key is so never in an argument, an address or a file of
// git.
func (f Folders) helper() string {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	return "!ploceus credential " + quote(f.Credential)
}

// Credential answers git with the files of folder. Without a token it says nothing: the repository may be public.
func Credential(out io.Writer, folder, action string) error {
	if action != "get" { // git also offers to keep or forget what it was given
		return nil
	}
	read := func(name, otherwise string) (string, error) {
		raw, err := os.ReadFile(filepath.Join(folder, name))
		if errors.Is(err, os.ErrNotExist) {
			return otherwise, nil
		}
		text := strings.TrimSpace(string(raw))
		if err == nil && strings.ContainsAny(text, "\r\n\x00") {
			err = fmt.Errorf("the file %s holds more than one line", name)
		}
		return text, err
	}
	token, err := read("token", "")
	if err != nil || token == "" {
		return err
	}
	name, err := read("username", "x-access-token") // the name that GitHub wants; others don't mind
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "username=%s\npassword=%s\n", name, token)
	return err
}
