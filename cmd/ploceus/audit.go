package main

import (
	"cmp"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lifetime"
)

// showAudit prints the log of the server, newest first. ns only narrows it: the log outlives the environment.
func showAudit(out, problems io.Writer, ns, person, since string) error {
	k, err := kube.Admin()
	if err != nil {
		return fmt.Errorf("the audit log is for cluster admins: %w", err)
	}
	filter := audit.Filter{Env: ns, Person: person}
	if since != "" {
		d, err := lifetime.ParsePeriod(since)
		if err != nil {
			return fmt.Errorf("since: %w", err)
		}
		now, err := k.Time()
		if err != nil {
			return err
		}
		filter.From = now.Add(-d)
	}
	entries, unreadable, err := audit.Read(k)
	if err != nil {
		return err
	}
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, e := range entries {
		if !filter.Keeps(e) {
			continue
		}
		e = e.Shown()
		at, _ := time.Parse(time.RFC3339, e.At) // one that can't be read shows as the year 1
		show := func(text string) string { return cmp.Or(text, "-") }
		who := show(e.Who)
		if !e.Checked && e.Who != "" {
			who += " (not checked)"
		}
		// A long choice of repositories would widen its column in every line: whole behind the last one, which has none.
		what, whole := kube.OneLine(e.What, 60), ""
		if what != e.What {
			whole = "\t" + e.What
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s%s\n", at.Local().Format(time.DateTime), who,
			show(e.Action), show(e.Env), show(e.Team), show(what), show(e.Detail), show(e.Outcome), whole)
	}
	if unreadable == 1 {
		fmt.Fprintln(problems, "1 entry can't be read")
	} else if unreadable > 1 {
		fmt.Fprintln(problems, unreadable, "entries can't be read")
	}
	return table.Flush()
}
