package kube

// Choosing a cluster elsewhere for the folder of the credentials, by a cluster admin who names a file and a context.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/vbrhino/ploceus/internal/config"
)

// Candidate is a context of a file of an admin that can be the cluster of the folder.
type Candidate struct {
	Choice     Choice
	ServerName string // tls-server-name, when the file has one
	// SignsIn says how the file signs in, without a value of it.
	SignsIn []string
	// file is what kubectl said of the context. It holds secrets.
	file []byte
}

type signIn struct {
	Certificate string `json:"client-certificate-data"`
	Key         string `json:"client-key-data"`
	Token       string `json:"token"`
	TokenFile   string `json:"tokenFile"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	Exec        *struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
		Env     []struct {
			Name string `json:"name"`
		} `json:"env"`
	} `json:"exec"`
	AuthProvider any            `json:"auth-provider"`
	As           string         `json:"as"`
	AsUID        string         `json:"as-uid"`
	AsGroups     []string       `json:"as-groups"`
	AsUserExtra  map[string]any `json:"as-user-extra"`
}

// ways are how the user signs in, with what of the file is shown quoted, so that it can't steer the terminal.
func (u signIn) ways() (ways []string, err error) {
	switch {
	case u.AuthProvider != nil:
		return nil, errors.New("it signs in with auth-provider, which isn't taken: an exec plugin does")
	case u.As != "" || u.AsUID != "" || len(u.AsGroups) > 0 || len(u.AsUserExtra) > 0:
		return nil, errors.New("it acts as somebody else: as, as-uid, as-groups or as-user-extra")
	case u.TokenFile != "" && !filepath.IsAbs(u.TokenFile):
		return nil, errors.New("its tokenFile is a relative path")
	case u.Exec != nil && strings.Contains(u.Exec.Command, "/") && !filepath.IsAbs(u.Exec.Command):
		return nil, fmt.Errorf("the program %q of its sign-in is a relative path: give the whole path, or a name that is looked up in the PATH", u.Exec.Command)
	}
	if u.Certificate != "" && u.Key != "" {
		ways = append(ways, "a client certificate")
	}
	if u.Token != "" {
		ways = append(ways, "a token")
	}
	if u.TokenFile != "" {
		ways = append(ways, fmt.Sprintf("a token from the file %q", u.TokenFile))
	}
	if u.Username != "" && u.Password != "" {
		ways = append(ways, "a user name with a password")
	}
	if e := u.Exec; e != nil && e.Command != "" {
		way := fmt.Sprintf("the program %q with %d arguments", e.Command, len(e.Args))
		var names []string
		for _, v := range e.Env {
			names = append(names, fmt.Sprintf("%q", v.Name))
		}
		if len(names) > 0 {
			way += " and the variables " + strings.Join(names, ", ")
		}
		ways = append(ways, way)
	}
	if len(ways) == 0 {
		return nil, errors.New("it has no way to sign in: a client certificate with its key, a token, a tokenFile, a user name with a password or a program")
	}
	return ways, nil
}

// Look reads that context of that file with one call of kubectl, and no cluster. The current context of the file and
// the kubeconfig of the person have no say. No error holds anything that kubectl said.
func Look(file, context string) (Candidate, error) {
	abs, err := filepath.Abs(file)
	if err != nil {
		return Candidate{}, err
	}
	// kubectl would join what a list names.
	if strings.ContainsRune(abs, os.PathListSeparator) {
		return Candidate{}, fmt.Errorf("--kubeconfig takes one file, whose path has no %q: %q", string(os.PathListSeparator), abs)
	}
	v, out, err := Cluster{Config: abs}.view("--context", context)
	if err != nil {
		return Candidate{}, fmt.Errorf("no context %q in %q, or kubectl can't read it", context, abs)
	}
	refused := func(err error) (Candidate, error) {
		return Candidate{}, fmt.Errorf("context %q of %q can't be chosen: %w", context, abs, err)
	}
	server, certificate, err := v.cluster()
	if err != nil {
		return refused(err)
	}
	switch {
	case Local(server):
		return refused(errors.New("its cluster is on this machine, which needs no choice"))
	case OnThisMachine(server):
		return refused(errors.New("its cluster is on this machine, which needs no choice when the file names it 127.0.0.1"))
	}
	var user signIn
	if len(v.Users) == 1 {
		user = v.Users[0].User
	}
	ways, err := user.ways()
	if err != nil {
		return refused(err)
	}
	return Candidate{
		Choice:     Choice{Server: server, Certificate: certificate, How: ByAdmin},
		ServerName: v.Clusters[0].Cluster.ServerName,
		SignsIn:    ways,
		file:       []byte(out),
	}, nil
}

// otherFolder is how a refusal ends: the person can keep this cluster in a folder of its own.
func otherFolder(err error) error {
	return fmt.Errorf("%w; PLOCEUS_HOME names another folder for this cluster", err)
}

// Fits refuses the choice of c by an admin while the folder has another record, a sign-in without its kubeconfig, or
// files that FitsFiles refuses.
func Fits(c Choice) error {
	old, chosen, err := ReadChoice()
	if err != nil {
		return otherFolder(err)
	}
	if chosen && !old.Same(c) {
		return otherFolder(fmt.Errorf("%s says that this folder belongs to %q with certificate %s", ChoiceFile(), old.Server, old.Certificate))
	}
	dir := config.Home()
	if there(filepath.Join(dir, "login.json")) && !there(filepath.Join(dir, LoginFile+".yaml")) {
		return fmt.Errorf("there is a sign-in in %s: run ploceus logout first", dir)
	}
	return FitsFiles(c)
}

func there(file string) bool {
	_, err := os.Lstat(file)
	return err == nil
}

// FitsFiles refuses the cluster c while the folder holds a key of another one, or a file that can't be told.
func FitsFiles(c Choice) error {
	dir := config.Home()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		base, yamlFile := strings.CutSuffix(e.Name(), ".yaml")
		// The scripts of the local cluster use these of the admin without asking what they are.
		own := yamlFile && (base == "admin" || base == "admin.toolbox" || base == LoginFile)
		if !yamlFile || !own && !EnvironmentName(strings.TrimSuffix(base, ".toolbox")) {
			continue
		}
		// It stays after a logout, and holds no key without a sign-in.
		if base == LoginFile && !there(filepath.Join(dir, "login.json")) {
			continue
		}
		file := filepath.Join(dir, e.Name())
		if !own {
			is, err := isKubeconfig(file)
			if err != nil {
				return otherFolder(fmt.Errorf("%s can't be read, so it can be of another cluster", file))
			}
			if !is {
				continue
			}
		}
		if err := (Cluster{Config: file}).holds(c); err != nil {
			if base == LoginFile {
				err = fmt.Errorf("%w; run ploceus logout first", err)
			}
			return otherFolder(err)
		}
	}
	return nil
}

// holds refuses the file of k when it isn't of the cluster c, or when that can't be told.
func (k Cluster) holds(c Choice) error {
	v, _, err := k.view()
	if err != nil {
		return fmt.Errorf("%s can't be read, so it can be of another cluster", k.Config)
	}
	server, certificate, err := v.cluster()
	if err != nil {
		return fmt.Errorf("%s can't be taken: %w", k.Config, err)
	}
	if server != c.Server || certificate != c.Certificate {
		return fmt.Errorf("%s is of another cluster, %q with certificate %s", k.Config, server, certificate)
	}
	return nil
}

// isKubeconfig tells apart what else can be a .yaml file of the folder, such as the settings of PLOCEUS_CONFIG.
func isKubeconfig(file string) (bool, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return false, err
	}
	var text any
	if err := yaml.Unmarshal(raw, &text); err != nil {
		return false, err
	}
	m, _ := text.(map[string]any) // a list or a word is none
	for _, key := range []string{"clusters", "contexts", "users", "current-context"} {
		if _, has := m[key]; has {
			return true, nil
		}
	}
	return m["kind"] == "Config", nil
}

// Choose makes c the cluster of the folder and its file that of the admin: first the record, so that a run that is cut
// off leaves no key without it, and is run again.
func Choose(c Candidate) (record, key string, err error) {
	dir := config.Home()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	if err := WriteChoice(c.Choice); err != nil {
		return "", "", err
	}
	key = filepath.Join(dir, "admin.yaml")
	return ChoiceFile(), key, writeBeside(key, c.file)
}

// RemoveKey removes the file of the admin who made the choice c, when it is of that cluster, and the copies
// admin.yaml.<digits> that a write beside it may have left. It gives the paths it removed.
func RemoveKey(c Choice) ([]string, error) {
	dir := config.Home()
	file := filepath.Join(dir, "admin.yaml")
	_, statErr := os.Lstat(file)
	exists := !errors.Is(statErr, os.ErrNotExist)
	if exists {
		server, err := comparable(c.Server)
		if err != nil {
			return nil, err
		}
		c.Server = server
		if err := (Cluster{Config: file}).holds(c); err != nil {
			return nil, fmt.Errorf("%w; remove it by hand", err)
		}
	}
	var copies []string
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, e := range entries {
		rest, ok := strings.CutPrefix(e.Name(), "admin.yaml.")
		// os.CreateTemp puts a 32-bit number there: a longer one, or one that starts with 0, is a file of a person.
		if n, err := strconv.ParseUint(rest, 10, 32); !ok || err != nil || strconv.FormatUint(n, 10) != rest {
			continue
		}
		path := filepath.Join(dir, e.Name())
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if info.Mode().IsRegular() {
			copies = append(copies, path)
		}
	}
	var removed []string
	if exists {
		if err := os.Remove(file); err != nil {
			return nil, fmt.Errorf("can't remove %s: %w", file, err)
		}
		removed = append(removed, file)
	}
	for _, path := range copies {
		if err := os.Remove(path); err != nil {
			return removed, fmt.Errorf("can't remove %s: %w", path, err)
		}
		removed = append(removed, path)
	}
	return removed, nil
}

// kubeconfigView is what kubectl says of a kubeconfig, as far as it matters here.
type kubeconfigView struct {
	Clusters []struct {
		Cluster struct {
			Server     string `json:"server"`
			Data       string `json:"certificate-authority-data"`
			Insecure   bool   `json:"insecure-skip-tls-verify"`
			Proxy      string `json:"proxy-url"`
			ServerName string `json:"tls-server-name"`
		} `json:"cluster"`
	} `json:"clusters"`
	Users []struct {
		User signIn `json:"user"`
	} `json:"users"`
}

// view is one context of the file of k, the current one without more. What kubectl says holds secrets, and so can its
// error and that of reading it.
func (k Cluster) view(more ...string) (kubeconfigView, string, error) {
	var v kubeconfigView
	args := append([]string{"config", "view", "--raw", "--minify", "--flatten"}, more...)
	out, err := k.Run(nil, append(args, "-o", "json")...)
	if err == nil {
		err = json.Unmarshal([]byte(out), &v)
	}
	if err == nil && len(v.Clusters) != 1 {
		err = errors.New("not one cluster")
	}
	return v, out, err
}
