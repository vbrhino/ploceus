package deploy

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

const (
	reuseFor       = 24 * time.Hour // after this a build picks up a base image that moved
	maxSourceFiles = 20_000
	maxSourceBytes = 200 << 20 // reading more takes about as long as asking the builder
)

var (
	digestRule = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	plainPath  = regexp.MustCompile(`^/?[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*/?$`)
	addRule    = regexp.MustCompile(`(?im)^\s*(ONBUILD\s+)?ADD\s`) // it may fetch something, and only the builder sees that change
	errUnclear = errors.New("the source can't be compared")
)

// reusable says whether the last image of this environment still stands for this source. When in doubt it builds.
func reusable(last kube.Build, source string, now time.Time) bool {
	at, err := time.Parse(time.RFC3339, last.At)
	age := now.Sub(at)
	return err == nil && age >= 0 && age < reuseFor && source != "" && last.Source == source && digestRule.MatchString(last.Digest)
}

// fingerprint identifies everything that decides what a build makes: how it is asked, the Dockerfile and the folder it gets.
// Files that .dockerignore leaves out count too, unless it names them plainly: that builds once too often, never too little.
func fingerprint(context string, b buildSpec, how []string) (string, error) {
	root, err := filepath.EvalSymlinks(context)
	if err != nil {
		return "", err
	}
	dockerfile, err := os.ReadFile(filepath.Join(context, b.dockerfile))
	if err != nil {
		return "", err
	}
	if addRule.Match(dockerfile) {
		return "", errUnclear
	}
	ignore, err := os.ReadFile(filepath.Join(context, b.dockerfile) + ".dockerignore")
	if errors.Is(err, fs.ErrNotExist) {
		ignore, err = os.ReadFile(filepath.Join(context, ".dockerignore"))
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	h := sha256.New()
	fmt.Fprintf(h, "%q %q %q\n", how, dockerfile, ignore)
	skip, files, size := ignored(ignore), 0, int64(0)
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if slices.Contains(skip, filepath.ToSlash(name)) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files, size = files+1, size+info.Size()
		if files > maxSourceFiles || size > maxSourceBytes {
			return errUnclear
		}
		return add(h, path, name, info)
	})
	return hex.EncodeToString(h.Sum(nil)), err
}

// add puts in what the builder looks at of one file. Its times aren't part of that.
func add(h io.Writer, path, name string, info fs.FileInfo) error {
	switch info.Mode().Type() {
	case fs.ModeDir:
		fmt.Fprintf(h, "%q %v\n", name, info.Mode())
	case fs.ModeSymlink:
		to, err := os.Readlink(path) // the builder gets the link, not what it points to
		fmt.Fprintf(h, "%q %v %q\n", name, info.Mode(), to)
		return err
	case 0:
		fmt.Fprintf(h, "%q %v %d\n", name, info.Mode(), info.Size())
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		if n, err := io.Copy(h, f); err != nil || n != info.Size() {
			return errors.Join(errUnclear, err)
		}
	default:
		return errUnclear
	}
	return nil
}

// ignored lists the paths that .dockerignore names without a pattern. With an exception in it, nothing is left out.
func ignored(file []byte) (paths []string) {
	for line := range strings.Lines(string(file)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "!") {
			return nil
		}
		path := strings.Trim(line, "/")
		if plainPath.MatchString(line) && path != "." && filepath.IsLocal(path) && filepath.Clean(path) == path {
			paths = append(paths, path)
		}
	}
	return paths
}
