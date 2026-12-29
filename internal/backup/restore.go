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
	t.teams(plan.Differs)
	printFile(out, f.file, r, unknown, now)
	needsGive, stays := printPlan(out, plan, t)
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
