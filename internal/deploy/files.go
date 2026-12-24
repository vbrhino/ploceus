package deploy

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// tree is a repository as a deploy reads it. A laptop follows every path, also out of the folder: it is the developer's
// own machine. In a pod, where root is set, nothing outside it can be read or built, also not through a link.
type tree struct {
	dir  string
	root *os.Root
}

// inside is name as it stands under the root; one that leads out keeps its "..", and the root refuses it.
func inside(name string) string { return filepath.Join(".", name) }

func (t tree) read(name string) ([]byte, error) {
	if t.root == nil {
		return os.ReadFile(filepath.Join(t.dir, name))
	}
	return t.root.ReadFile(inside(name))
}

// real is the path to hand to a program that reads it itself. A pod gets it without links.
func (t tree) real(name string) (string, error) {
	path := filepath.Join(t.dir, name)
	if t.root == nil {
		return path, nil
	}
	if _, err := t.root.Stat(inside(name)); err != nil {
		return "", fmt.Errorf("%q isn't a file or folder inside the repository; a link in it has to be relative: %w", name, err)
	}
	return filepath.EvalSymlinks(path)
}

// folder is what is in the folder name, links not followed.
func (t tree) folder(name string) (fs.FS, error) {
	if t.root != nil {
		return fs.Sub(t.root.FS(), filepath.ToSlash(inside(name)))
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(t.dir, name))
	if err != nil {
		return nil, err
	}
	return os.DirFS(resolved), nil
}
