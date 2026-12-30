// Package people is who may use this installation, as ConfigMaps in a namespace of their own.
package people

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vbrhino/ploceus/internal/kube"
)

// Namespace holds the people. platform/chart/templates/server.yaml makes it.
const Namespace = "ploceus-people"

// The states of a person. Any other one gives no rights.
const (
	Waiting  = "waiting"
	Approved = "approved"
	Refused  = "refused"
	Blocked  = "blocked"
)

const (
	label      = "ploceus.dev/people" // what an object is: kindPerson, kindAdmins or kindTeam
	kindPerson = "person"
	kindAdmins = "admins" // also the name of the one object of that kind
	kindTeam   = "team"
)

type Person struct {
	Key, Issuer, Subject, Login string
	State                       string
	Asked, Decided, By          string
	Team                        string // the one they asked for
	Sessions                    []Session
	version                     string // resourceVersion
}

// Directory is everybody at one moment.
type Directory struct {
	People   map[string]Person
	Admins   map[string]bool // the global admins: only those who are approved
	Teams    map[string]Team // by name
	Standard Limits          // what the values of the chart give every team, as far as it can be used
	Problems []string        // objects that are passed over, and why

	grants        map[string]string            // the entries of admins, also of who isn't approved
	data          map[string]map[string]string // of every person, as their object holds it
	adminsVersion string
	admins        bool            // the object of the global admins was read
	unread        map[string]bool // teams with an entry that can't be read
	skipped       map[string]bool // names of the objects in Problems
	unanswered    string          // why the values of the chart weren't read
}

// Key is that of a person. A name can go to somebody else; the provider and its number can't.
func Key(issuer, subject string) string {
	sum := sha256.Sum256([]byte(issuer + "\n" + subject))
	return hex.EncodeToString(sum[:])[:20]
}

// check refuses what can't say who somebody is. A newline separates the two in the key.
func check(issuer, subject string) error {
	switch {
	case issuer == "" || strings.ContainsFunc(issuer, unicode.IsControl):
		return fmt.Errorf("%q is not the address of a provider", issuer)
	case subject == "" || utf8.RuneCountInString(subject) > 255 || strings.ContainsFunc(subject, unicode.IsControl):
		return fmt.Errorf("%q is not the number of an account", subject)
	}
	return nil
}

// shown is a login as it is kept and printed: it comes from outside.
func shown(login string) string { return kube.OneLine(login, 60) }

type object struct {
	Metadata struct {
		Name, ResourceVersion string
		Labels                map[string]string
	}
	Data map[string]string
}

// Read gives everybody, with what holds for each team. It never fails on the values of the chart, or nobody could sign
// in, be blocked or be taken out of a team while those can't be read.
func Read(k kube.Cluster) (Directory, error) {
	given := make(chan standard, 1)
	go func() { given <- readStandard(k) }() // beside the list: this runs under the lock, and every two seconds
	var list struct{ Items []object }
	err := k.In(Namespace).Get(&list, "configmaps", "-l", label)
	values := <-given // before any return: no kubectl outlives the lock
	if err != nil {
		return Directory{}, err
	}
	d := Directory{People: map[string]Person{}, Admins: map[string]bool{}, Teams: map[string]Team{}, grants: map[string]string{}, unread: map[string]bool{}, skipped: map[string]bool{}}
	for _, o := range list.Items {
		name, kind := o.Metadata.Name, o.Metadata.Labels[label]
		switch {
		case kind == kindTeam:
			d.addTeam(o)
		case kind == kindAdmins && name == kindAdmins:
			d.grants, d.adminsVersion, d.admins = o.Data, o.Metadata.ResourceVersion, true
		case kind == kindPerson:
			d.add(o)
		default:
			d.skip(name, "its name and its label don't go together")
		}
	}
	d.countRoles()
	d.hold(values)
	for _, key := range slices.Sorted(maps.Keys(d.grants)) {
		var grant struct{ By, At string }
		if err := json.Unmarshal([]byte(d.grants[key]), &grant); err != nil {
			return Directory{}, fmt.Errorf("the global admins can't be read: entry %q of configmap %s in %s: %w", key, kindAdmins, Namespace, err)
		}
		if d.People[key].State == Approved {
			d.Admins[key] = true
		}
	}
	return d, nil
}

func (d *Directory) add(o object) {
	p := Person{Issuer: o.Data["issuer"], Subject: o.Data["subject"], Login: shown(o.Data["login"]), State: o.Data["state"],
		Asked: o.Data["asked"], Decided: o.Data["decided"], By: o.Data["by"], Team: o.Data["team"], version: o.Metadata.ResourceVersion}
	p.Key = Key(p.Issuer, p.Subject)
	if err := check(p.Issuer, p.Subject); err != nil {
		d.skip(o.Metadata.Name, err.Error())
	} else if o.Metadata.Name != "person-"+p.Key {
		d.skip(o.Metadata.Name, "its name isn't the key of the account in it")
	} else {
		// Unreadable ones are none: that person signs in again, and the others aren't bothered.
		if raw := o.Data["sessions"]; raw != "" && json.Unmarshal([]byte(raw), &p.Sessions) != nil {
			p.Sessions = nil
			d.Problems = append(d.Problems, fmt.Sprintf("configmap %s in %s: its sessions can't be read; signing in again writes them anew", o.Metadata.Name, Namespace))
		}
		d.People[p.Key] = p
		if d.data == nil {
			d.data = map[string]map[string]string{}
		}
		d.data[p.Key] = o.Data
	}
}

func (d *Directory) skip(name, why string) {
	d.skipped[name] = true
	d.Problems = append(d.Problems, fmt.Sprintf("configmap %s in %s is passed over: %s", name, Namespace, why))
}

// Write is one object to make, or to change when it was read before.
type Write struct {
	Name, Kind string
	Fields     map[string]string
	Null       []string // fields that a change takes away, in the same patch as Fields
	version    string   // empty: make it
	remove     bool     // take the object away, as it was read
	account    bool     // Name is the account of a person to remove, not a ConfigMap
}

// Hold gives do everybody as just read, and keeps every change of this server out until it returns. do changes nothing
// here: Change, Decide, NewSession and the others would wait for do to end, for ever. by says whose turn it is; ctx ends
// the wait for it, and nothing that do began.
func Hold(ctx context.Context, k kube.Cluster, by Waiter, do func(Directory) error) error {
	release, err := changing.take(ctx, by)
	if err != nil {
		return err
	}
	defer release()
	d, err := Read(k)
	if err != nil {
		return err
	}
	if err := gone(ctx, by); err != nil {
		return err
	}
	return do(d)
}

// gone is that who asked hung up before anything was written for them.
func gone(ctx context.Context, by Waiter) error {
	if by.begun || ctx.Err() == nil {
		return nil
	}
	return errors.Join(ErrBusy, ctx.Err())
}

// Change reads, lets decide choose, and writes; on a conflict all three again. decide has no side effects. An account
// that can't be removed holds nothing else up: the rest is written, and the error is a KeyStays. by and ctx are those of
// Hold: from the first write on it finishes, whoever hung up.
func Change(ctx context.Context, k kube.Cluster, by Waiter, decide func(Directory) ([]Write, error)) error {
	release, err := changing.take(ctx, by)
	if err != nil {
		return err
	}
	defer release()
	var last string
	var stays error
	_, err = kube.UntilSettled(func() (int, error) {
		d, err := Read(k)
		if err != nil {
			return 0, err
		}
		writes, err := decide(d)
		if err != nil {
			return 0, err
		}
		stays = nil
		if err := gone(ctx, by); err != nil {
			return 0, err
		}
		for _, w := range writes { // before the first write: else half of it is done
			if d.skipped[w.Name] {
				return 0, fmt.Errorf("configmap %s in %s is in the way, and isn't a valid one; look at it with kubectl and remove it", w.Name, Namespace)
			}
		}
		for _, w := range writes {
			by.begun = true
			if w.account {
				if err := removeAccount(k.In(Namespace), w.Name); err != nil {
					stays = KeyStays{w.Name, err}
				}
				continue
			}
			last = w.Name
			if err := write(k.In(Namespace), w); err != nil {
				return 0, err
			}
		}
		return 0, nil
	})
	if errors.Is(err, kube.ErrChanged) {
		return fmt.Errorf("configmap %s in %s can't be written: it keeps changing, or it has no label %s; look at it with kubectl", last, Namespace, label)
	}
	return cmp.Or(err, stays)
}

// removal is an object to take away as it was read.
type removal struct{ name, version string }

// remove takes away an object that nobody counts any more. One that changed since it was read stays, and no failure
// stops what it came along with: the next one tries again.
func remove(k kube.Cluster, r removal) {
	err := deletion(k, r.name, r.version)
	if err != nil && !strings.Contains(err.Error(), "(Conflict)") && !strings.Contains(err.Error(), "(NotFound)") {
		fmt.Fprintln(os.Stderr, "an expired request isn't removed:", err)
	}
}

// deletion removes an object only while it is as it was read.
func deletion(k kube.Cluster, name, version string) error {
	options, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": map[string]string{"resourceVersion": version}})
	if err == nil {
		_, err = k.Run(options, "delete", "--raw", "/api/v1/namespaces/"+Namespace+"/configmaps/"+name, "-f", "-")
	}
	return err
}

func write(k kube.Cluster, w Write) error {
	if w.remove {
		err := deletion(k, w.Name, w.version)
		if err != nil && (strings.Contains(err.Error(), "(Conflict)") || strings.Contains(err.Error(), "(NotFound)")) {
			return kube.ErrChanged
		}
		return err
	}
	meta := map[string]any{"name": w.Name, "labels": map[string]string{label: w.Kind, kube.BackupLabel: "true"}}
	change := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": w.Fields}
	args := []string{"create", "-f", "-"}
	if w.version != "" {
		data := map[string]any{}
		for name, value := range w.Fields {
			data[name] = value
		}
		for _, name := range w.Null {
			data[name] = nil
		}
		// Only the one label: a merge leaves the label of the kind, and anything else somebody else put on, alone.
		change = map[string]any{"metadata": map[string]any{"resourceVersion": w.version, "labels": map[string]string{kube.BackupLabel: "true"}}, "data": data}
		// On stdin: an argument has a limit, and a team can have very many entries.
		args = []string{"patch", "configmap", w.Name, "--type=merge", "--patch-file=/dev/stdin"}
	}
	raw, err := json.Marshal(change)
	if err != nil {
		return err
	}
	_, err = k.Run(raw, args...)
	switch {
	case err == nil:
		return nil
	case strings.Contains(err.Error(), "(AlreadyExists)"), strings.Contains(err.Error(), "(Conflict)"):
		return kube.ErrChanged
	case strings.Contains(err.Error(), "(NotFound)") && w.version != "": // removed since it was read
		return kube.ErrChanged
	case strings.Contains(err.Error(), "(NotFound)"): // a list of a namespace that isn't there is only empty
		return fmt.Errorf("the server isn't installed here yet, see \"Install with the chart\" in the guide: %w", err)
	}
	return err
}
