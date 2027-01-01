package runs

import (
	"fmt"
	"path"
	"strings"
	"unicode"
)

const (
	mostCaches  = 10
	longestPath = 512
)

// ownFolders are what a run or the container runtime has of its own: a cache there would hide it or be hidden.
var ownFolders = []string{"/work", "/out", "/ctl", "/tools", "/chunks", "/cache", "/proc", "/sys", "/dev", "/etc",
	"/var/run/secrets", "/run/secrets"}

// programs are where an image has its programs: an empty folder there, or above it, hides them. In them a tool can have a
// cache.
var programs = []string{"/bin", "/sbin", "/lib", "/lib64", "/usr/bin", "/usr/sbin", "/usr/lib", "/usr/local/bin"}

// Cache checks the folders of a run that stay for the next one.
func Cache(paths []string) error {
	if len(paths) > mostCaches {
		return fmt.Errorf("%d folders, more than %d", len(paths), mostCaches)
	}
	for i, p := range paths {
		if err := cachePath(p); err != nil {
			return err
		}
		for _, other := range paths[:i] {
			if within(p, other) || within(other, p) {
				return fmt.Errorf("%q and %q: one is the other or lies in it", other, p)
			}
		}
	}
	return nil
}

func cachePath(p string) error {
	switch {
	case !path.IsAbs(p):
		return fmt.Errorf("%q: write it out in full, such as /root/.m2/repository", p)
	case p == "/":
		return fmt.Errorf("%q: the whole file system can't be a cache", p)
	case path.Clean(p) != p:
		return fmt.Errorf("%q: write it as %q", p, path.Clean(p))
	case len(p) > longestPath:
		return fmt.Errorf("%q: longer than %d bytes", p, longestPath)
	case strings.ContainsFunc(p, unicode.IsControl):
		return fmt.Errorf("%q: a path with a control character", p)
	case strings.Contains(p, ":"):
		return fmt.Errorf("%q: Kubernetes takes no %q in the path of a mount", p, ":")
	}
	for _, own := range ownFolders {
		if within(p, own) || within(own, p) {
			return fmt.Errorf("%q: the run has %s of its own", p, own)
		}
	}
	for _, of := range programs {
		if within(of, p) {
			return fmt.Errorf("%q: it would hide the programs of the image in %s", p, of)
		}
	}
	return nil
}

// within says whether the clean path p is dir or lies in it.
func within(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }
