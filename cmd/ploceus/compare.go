package main

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/vbrhino/ploceus/internal/compare"
	"github.com/vbrhino/ploceus/internal/kube"
)

func compareEnvironments(out io.Writer, names []string) error {
	if len(names) != 2 {
		return errors.New("use: ploceus compare <a> <b>")
	}
	if names[0] == names[1] {
		return fmt.Errorf("%s is named twice; give two environments", names[0])
	}
	for _, ns := range names {
		if !kube.EnvironmentName(ns) {
			return fmt.Errorf("%q is no environment; \"ploceus env list\" shows them", ns)
		}
	}
	var read [2]compare.Environment
	for i, ns := range names {
		k, err := kube.Developer(ns)
		if err != nil {
			return err
		}
		if read[i], err = compare.Read(k); err != nil {
			return err
		}
	}
	printCompared(out, compare.Of(read[0], read[1]))
	return nil
}

func printCompared(out io.Writer, r compare.Result) {
	if !r.Differs() {
		fmt.Fprintf(out, "%s and %s don't differ: the infra, %s and %s are the same\n", r.A, r.B,
			count(r.SameRepos, "repository", "repositories"), count(r.SameVariables, "variable", "variables"))
		return
	}
	fmt.Fprintln(out, "repositories")
	for _, env := range r.ReposUnread {
		fmt.Fprintf(out, "  the record of the repositories can't be read in %s\n", env)
	}
	for _, repo := range r.Repos {
		fmt.Fprintf(out, "  %s: %s\n", plain(repo.Name), ofRepo(r, repo))
	}
	if len(r.ReposUnread) == 0 {
		fmt.Fprintf(out, "  %s the same\n", isOrAre(r.SameRepos, "repository", "repositories"))
	}
	fmt.Fprintln(out, "infra")
	printInfra(out, r)
	fmt.Fprintln(out, "variables")
	for _, a := range r.Alone {
		what := a.Workload
		if a.Container != "" {
			what += ", container " + a.Container
		}
		fmt.Fprintf(out, "  %s: only in %s\n", what, a.In)
	}
	for _, v := range r.Variables {
		why := ""
		if v.Why != "" {
			why = ": " + plain(v.Why)
		}
		fmt.Fprintf(out, "  %s, container %s: %s %s%s\n", v.Workload, v.Container, plain(v.Name), v.Says, why)
	}
	fmt.Fprintf(out, "  %s the same\n", isOrAre(r.SameVariables, "variable", "variables"))
}

func printInfra(out io.Writer, r compare.Result) {
	i := r.Infra
	if i.Same() {
		fmt.Fprintln(out, "  the same")
	}
	for _, env := range i.Unread {
		fmt.Fprintf(out, "  the record of the infra can't be read in %s\n", env)
	}
	if i.VersionA != i.VersionB {
		version := func(v string) string {
			if v == "" {
				return "no infra"
			}
			return "version " + plain(v)
		}
		fmt.Fprintf(out, "  %s in %s, %s in %s\n", version(i.VersionA), r.A, version(i.VersionB), r.B)
	}
	for _, l := range []struct {
		what, env string
		names     []string
	}{{"only", r.A, i.OnlyA}, {"only", r.B, i.OnlyB}, {"central only", r.A, i.SharedA}, {"central only", r.B, i.SharedB}} {
		if len(l.names) > 0 {
			fmt.Fprintf(out, "  %s in %s: %s\n", l.what, l.env, plain(strings.Join(l.names, ", ")))
		}
	}
}

// ofRepo says of a repository what runs where, and why a commit doesn't tell that.
func ofRepo(r compare.Result, repo compare.Repo) string {
	var said []string
	a, b := repo.A, repo.B
	version := func(s compare.Side) string {
		if s.Commit == "" {
			return "an unknown commit"
		}
		ref := s.Ref
		if ref == "" {
			ref = "working copy"
		}
		return fmt.Sprintf("commit %s (%s)", plain(s.Commit[:min(7, len(s.Commit))]), plain(ref))
	}
	switch {
	case a.Deployed && !b.Deployed:
		said = append(said, "only in "+r.A)
	case b.Deployed && !a.Deployed:
		said = append(said, "only in "+r.B)
	case a.Deployed && (a.Commit != b.Commit || a.Commit == ""):
		said = append(said, fmt.Sprintf("%s in %s, %s in %s", version(a), r.A, version(b), r.B))
	case a.Deployed:
		said = append(said, version(a)+" in both")
	}
	for _, side := range []struct {
		env string
		s   compare.Side
	}{{r.A, a}, {r.B, b}} {
		if side.s.Deployed && !side.s.Unread && side.s.Ref == "" {
			said = append(said, "a working copy in "+side.env+", so the commit doesn't say what runs there")
		}
		if side.s.Unread {
			said = append(said, "its record can't be read in "+side.env)
		}
		switch side.s.Last {
		case "":
		case "unreadable":
			said = append(said, "the record of its last deploy can't be read in "+side.env)
		case "running":
			said = append(said, "a deploy goes on in "+side.env+", so the commit doesn't say what runs there")
		case "not ready":
			said = append(said, "the last deploy was applied in "+side.env+" but failed after that")
		case "half removed":
			said = append(said, "not fully removed in "+side.env)
		case "failed":
			said = append(said, "the last deploy failed in "+side.env+", "+onRecord(side.s.Deployed))
		case "unfinished":
			said = append(said, "the last deploy never ended in "+side.env+", "+onRecord(side.s.Deployed))
		default:
			said = append(said, "the last deploy "+plain(side.s.Last)+" in "+side.env+
				", so the commit doesn't say what runs there")
		}
	}
	return strings.Join(said, "; ")
}

// onRecord says the rest of a sentence about a deploy that failed or never ended.
func onRecord(inRepos bool) string {
	if inRepos {
		return "so the commit doesn't say what runs there"
	}
	return "and nothing of it is on record there"
}

// plain keeps a name from the cluster from acting on a terminal.
func plain(s string) string { return kube.OneLine(s, 200) }

func count(n int, one, more string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, more)
}

func isOrAre(n int, one, more string) string {
	if n == 1 {
		return count(n, one, more) + " is"
	}
	return count(n, one, more) + " are"
}
