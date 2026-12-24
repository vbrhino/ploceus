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
func showAudit(out, problems io.Writer, ns, since string) error {
	k, err := kube.Admin()
	if err != nil {
		return fmt.Errorf("the audit log is for cluster admins: %w", err)
	}
	var from time.Time
	if since != "" {
		d, err := lifetime.ParsePeriod(since)
		if err != nil {
			return fmt.Errorf("since: %w", err)
		}
		now, err := k.Time()
		if err != nil {
			return err
		}
		from = now.Add(-d)
	}
	entries, unreadable, err := audit.Read(k)
	if err != nil {
		return err
	}
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, e := range entries {
		at, err := time.Parse(time.RFC3339, e.At)
		if ns != "" && e.Env != ns || err == nil && at.Before(from) {
			continue
		}
		// What is in the cluster can have been written by hand: no second line, no colour.
		show := func(text string) string { return cmp.Or(kube.OneLine(text, 100), "-") }
		who := show(e.Who)
		if !e.Checked && e.Who != "" {
			who += " (not checked)"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", at.Local().Format(time.DateTime), who,
			show(e.Action), show(e.Env), show(e.Team), show(e.What), show(e.Detail), show(e.Outcome))
	}
	if unreadable == 1 {
		fmt.Fprintln(problems, "1 entry can't be read")
	} else if unreadable > 1 {
		fmt.Fprintln(problems, unreadable, "entries can't be read")
	}
	return table.Flush()
}
