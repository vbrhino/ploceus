package main

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/people"
)

// peopleCluster is the cluster for who installs: nothing else may name people.
func peopleCluster() (kube.Cluster, error) {
	k, err := kube.Admin()
	if err != nil {
		return k, fmt.Errorf("people are for cluster admins: %w", err)
	}
	return k, nil
}

func addPerson(out io.Writer, name, number, issuer string, admin, yes bool) error {
	k, err := peopleCluster()
	if err != nil {
		return err
	}
	a, err := people.Find(people.GitHubAPI, name, number, issuer)
	if err != nil {
		return err
	}
	return people.Add(out, k, a, admin, yes)
}

func showPeople(out, problems io.Writer) error {
	k, err := peopleCluster()
	if err != nil {
		return err
	}
	d, err := people.Read(k)
	if err != nil {
		return err
	}
	now := k.TimeOrLocal()
	there := slices.DeleteFunc(slices.Collect(maps.Values(d.People)), func(p people.Person) bool { return p.Gone(now) })
	all := slices.SortedFunc(slices.Values(there), func(a, b people.Person) int {
		return cmp.Or(strings.Compare(a.Login, b.Login), strings.Compare(a.Key, b.Key))
	})
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, p := range all {
		// What is in the cluster can have been written by hand: no second line, no colour.
		show := func(text string) string { return cmp.Or(kube.OneLine(text, 100), "-") }
		role := ""
		if d.Admins[p.Key] {
			role = "global admin"
		}
		state := show(p.State)
		if left, ends := p.Left(now); ends {
			state += ", " + daysLeft(left)
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", show(p.Login), show(p.Subject), show(p.Issuer), state, show(role))
	}
	for _, problem := range d.Problems {
		fmt.Fprintln(problems, problem)
	}
	if len(all) == 0 {
		fmt.Fprintln(problems, "nobody is on the list; name the first admin: ploceus people add <github name> --admin")
	}
	return table.Flush()
}

// daysLeft counts a day that began as one that is left.
func daysLeft(left time.Duration) string {
	days := int((left + 24*time.Hour - 1) / (24 * time.Hour))
	if days == 1 {
		return "1 day left"
	}
	return fmt.Sprintf("%d days left", days)
}
