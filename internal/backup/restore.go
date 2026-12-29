package backup

// The words of a restore: what the file is, and what differs from what holds here.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// Restore says what putting a file back would do, and does it with yes. text is the file, give are names or numbers of
// it, and take names things of it, such as catalog/shop.
func Restore(out io.Writer, k kube.Cluster, text []byte, give, take []string, yes bool) error {
	f, err := parse(text)
	if err != nil {
		return err
	}
	taken, err := f.taking(take)
	if err != nil {
		return err
	}
	list, err := listUID(k)
	if err != nil {
		return err
	}
	now, err := k.Time()
	if err != nil {
		return err
	}
	r, unknown := f.putting(list == f.Backup.List, give)
	r.Take = taken
	plan, err := people.Look(k, r, now)
	if err != nil {
		return err
	}
	// All is read and planned before the first write.
	t, err := lookThings(k, f.file, r.Same, taken)
	if err != nil {
		return err
	}
	gone, shared, err := lookEnvironments(k, f.file)
	if err != nil {
		return err
	}
	t.teams(plan.Differs)
	printFile(out, f.file, r, unknown, now)
	needsGive, stays := printPlan(out, plan, t)
	section(out, notHere, gone)
	section(out, "the shared infra", shared)
	if len(gone) > 0 || len(shared) > 0 {
		stays = true
	}
	refusals := slices.Concat(plan.Refusals, t.refused)
	writes := plan.Writes() || len(t.times) > 0 || len(t.entries) > 0
	var needs []string
	if needsGive {
		needs = append(needs, "--give")
	}
	if len(t.withheld) > 0 {
		needs = append(needs, "--take")
	}
	switch {
	case len(refusals) > 0:
		section(out, "refused", refusals)
		return errors.New("nothing is written: see what is refused")
	case !writes && len(needs) == 0:
		but := ""
		if stays {
			but = ", but for what is named above"
		}
		fmt.Fprintln(out, "everything of the file is here"+but)
		return nil
	case !writes:
		fmt.Fprintln(out, "nothing to write: what the file has more needs "+strings.Join(needs, " or "))
		return nil
	case !yes:
		return errors.New("nothing is written; repeat with --yes")
	}
	if plan.Writes() {
		again, err := people.PutBack(context.Background(), k, r, plan, now)
		if err != nil {
			return err
		}
		if again {
			fmt.Fprintln(out, "something changed meanwhile, so not all of this may be written: run it again without --yes to see what holds")
		}
	}
	if err := t.write(k); err != nil {
		return err
	}
	fmt.Fprintln(out, "put back")
	return nil
}

// notHere is the title of what the file has and this cluster doesn't, and which nothing makes.
const notHere = "not here, and not made: their data isn't in the file. Make them again and deploy"

// lookEnvironments gives the lines about the environments of the file that aren't here, and about the shared infra.
// Neither is written: what runs in an environment and what its volumes hold aren't in the file, and an empty one of
// the same name would look restored. A file without either part asks the cluster nothing.
func lookEnvironments(k kube.Cluster, f file) (gone, shared []string, err error) {
	if len(f.Environments) > 0 {
		var here map[string]bool
		here, err = hereEnvironments(k)
		if err != nil {
			return nil, nil, err
		}
		for _, name := range slices.Sorted(maps.Keys(f.Environments)) {
			if !here[name] {
				gone = append(gone, f.Environments[name].says(name))
			}
		}
	}
	if f.SharedInfra == nil || f.SharedInfra.Version == "" {
		return gone, nil, nil
	}
	version := f.SharedInfra.Version
	here, _, err := deploy.SharedRecord(k)
	unread := errors.Is(err, deploy.ErrSharedRecord)
	if err != nil && !unread {
		return nil, nil, err
	}
	switch {
	case !usableVersion(version): // what stands in the file is no version, so nothing is compared with it
		shared = append(shared, "the version in the file can't be read")
	case unread:
		shared = append(shared, version+" in the file; the one here can't be read")
	case here == "":
		there, err := kube.Elsewhere()
		if err != nil {
			return nil, nil, err
		}
		install := "ploceus shared install --version " + version
		if there {
			install = "a global admin installs that version on the page of the server"
		}
		shared = append(shared, version+" in the file, none here: "+install)
	case here != version:
		shared = append(shared, version+" in the file, "+here+" here; it stays")
	}
	return gone, shared, nil
}

// hereEnvironments are the names that this cluster has for an environment.
func hereEnvironments(k kube.Cluster) (map[string]bool, error) {
	names, err := k.Environments()
	if err != nil {
		return nil, err
	}
	here := map[string]bool{}
	for _, n := range names {
		here[n.Metadata.Name] = true
	}
	return here, nil
}

// says is an environment of the file as one line: whom it is of, its team, and which repositories are in it, at which
// commit.
func (e environment) says(name string) string {
	text := name
	if e.Owner.Name != "" {
		text += " of " + e.Owner.Name
	}
	if e.Owner.Number != "" {
		text += fmt.Sprintf(", number %s at %s", e.Owner.Number, e.Owner.Provider)
	}
	if e.Team != "" {
		text += ", team " + e.Team
	}
	if len(e.Repositories) == 0 {
		return text + ": nothing deployed"
	}
	var repos []string
	for _, repo := range slices.Sorted(maps.Keys(e.Repositories)) {
		r := e.Repositories[repo]
		one := repo
		switch {
		case r.Ref == "" && r.Commit != "":
			one += " from a working copy of " + r.Commit
		case r.Ref == "":
			one += " from a working copy"
		case r.Commit != "":
			one += " at " + r.Commit + " (" + r.Ref + ")"
		default:
			one += " (" + r.Ref + ")"
		}
		repos = append(repos, one)
	}
	return text + ": " + strings.Join(repos, ", ")
}

// line is a line as it is printed: no second line, no colour, and nothing cut, or a right at its end would be hidden.
// A text of the file or the cluster that can be long is cut before it goes in.
func line(text string) string { return kube.OneLine(text, mostBytes) }

func short(texts []string) (cut []string) {
	for _, text := range texts {
		cut = append(cut, kube.OneLine(text, 300))
	}
	return cut
}

func section(out io.Writer, title string, lines []string) {
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(out, "\n%s:\n", title)
	for _, text := range lines {
		fmt.Fprintln(out, "  "+line(text))
	}
}

func printFile(out io.Writer, f file, r people.Restoring, unknown []string, now time.Time) {
	age := ""
	if made, err := time.Parse(time.RFC3339, f.Backup.Made); err == nil {
		age = fmt.Sprintf(", %d days ago", int(max(now.Sub(made), 0)/(24*time.Hour)))
	}
	which := "of another list of people than the one here"
	if r.Same {
		which = "of this list of people"
	}
	fmt.Fprintf(out, "the file was made on %s%s, and is %s\n", line(f.Backup.Made), age, which)
	if !r.Same {
		fmt.Fprintf(out, "Who was blocked or taken out after %s isn't known to this file and gets in again: look through the list first.\n", line(f.Backup.Made))
	}
	providers := map[string]int{}
	for _, p := range f.People {
		providers[p.Provider]++
	}
	for _, provider := range slices.Sorted(maps.Keys(providers)) {
		fmt.Fprintf(out, "people of %s in the file: %d\n", line(provider), providers[provider])
	}
	section(out, "the file is missing", short(f.Backup.Missing))
	section(out, "not known to this version, and passed over", short(unknown))
}

// printPlan says whether something needs --give, and whether something of the file isn't so here without that.
func printPlan(out io.Writer, plan people.Plan, t things) (needsGive, differs bool) {
	var gets, blocked, give, stays []string
	for _, fate := range plan.Fates {
		p := fate.Person
		who := fmt.Sprintf("%s, number %s at %s", kube.OneLine(p.Name, 60), p.Number, kube.OneLine(p.Provider, 200))
		with := func(parts []string) string { return who + ": " + strings.Join(parts, ", ") }
		not := ""
		if fate.NotGiven != "" {
			not = "; not given: " + fate.NotGiven
		}
		switch {
		case fate.Blocks:
			blocked = append(blocked, with(append([]string{"blocked"}, fate.Gets...))+not)
		case len(fate.Gets) > 0:
			gets = append(gets, with(fate.Gets)+not)
		case fate.NotGiven != "":
			stays = append(stays, who+": "+fate.Here+not)
		}
		if len(fate.Withheld) > 0 {
			give = append(give, fmt.Sprintf("%s; here: %s; the file: %s", who, fate.Here, strings.Join(fate.Withheld, ", ")))
		}
		if fate.Stays != "" {
			stays = append(stays, who+": "+fate.Stays)
		}
	}
	stays = append(stays, t.stays...)
	section(out, "gets in", gets)
	section(out, "blocked again", blocked)
	section(out, "teams made anew", plan.Made)
	section(out, "only with --give", give)
	section(out, "goes back", t.back)
	section(out, "only with --take", t.withheld)
	section(out, "stays as it is here", stays)
	section(out, "will be cleaned up", plan.Cleaned)
	section(out, "will be deleted within 72 hours by these times", t.deleted)
	if t.untold > 0 {
		fmt.Fprintf(out, "\nenvironments of which it can't be told whether these times delete them: %d\n", t.untold)
	}
	section(out, "Secrets that are missing", t.missing)
	return len(give) > 0, len(stays) > 0 || len(t.missing) > 0
}
