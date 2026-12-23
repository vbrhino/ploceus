package main

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/deploy"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lease"
	"github.com/vbrhino/ploceus/internal/lifetime"
	"github.com/vbrhino/ploceus/internal/wake"
)

func sleepWake(out io.Writer, ns, verb, repo string, wait bool) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	if verb == "sleep" {
		n, err := lifetime.Sleep(k, nil)
		fmt.Fprintf(out, "sleep %s: %d workloads\n", ns, n)
		return err
	}
	if err := k.Touch(); err != nil {
		return err
	}
	n, err := wake.Request(k, repo)
	fmt.Fprintf(out, "wake %s: %d workloads queued\n", ns, n)
	if err != nil || !wait {
		return err
	}
	if repo == "" {
		return wake.Await(k, out, wake.Everything)
	}
	use, err := wake.ReadInfraUse(k)
	if err != nil {
		return err
	}
	return wake.Await(k, out, use.OfWake(repo))
}

func status(out io.Writer, ns string) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	if err := deploy.InfraStatus(k, out); err != nil {
		return err
	}
	if err := deploy.RepoStatus(k, out); err != nil {
		return err
	}
	all, err := k.Workloads()
	if err != nil {
		return err
	}
	for _, w := range all {
		if w.Stands() != "" {
			continue
		}
		asleep := ""
		if by := w.ReplacedBy(); by != "" {
			asleep = " " + lease.DescribeSession(by)
		} else if w.Asleep() {
			asleep = " asleep"
			if w.Queued() {
				asleep = " queued: " + w.Metadata.Annotations[kube.MessageKey]
			}
		}
		fmt.Fprintf(out, "%s/%s %d/%d%s\n", w.Kind, w.Metadata.Name, w.Status.ReadyReplicas, w.Replicas(), asleep)
	}
	hosts, err := k.Run(nil, "get", "ingress", "-o", `jsonpath={range .items[*].spec.rules[*]}http://{.host}`+config.HTTPPort+`{"\n"}{end}`)
	fmt.Fprint(out, hosts)
	return err
}

func logs(out io.Writer, ns, name string) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	if !kube.NamePattern.MatchString(name) {
		return errors.New("logs needs a workload name")
	}
	kind := "deployment"
	if all, err := k.Workloads(); err == nil {
		for _, w := range all {
			if w.Metadata.Name == name {
				kind = strings.ToLower(w.Kind)
			}
		}
	}
	if _, err := k.Run(nil, "get", "job", name); err == nil {
		kind = "job"
	}
	text, err := k.Run(nil, "logs", kind+"/"+name, "--tail=500", "--all-containers", "--all-pods", "--prefix", "--timestamps")
	fmt.Fprint(out, text)
	return err
}
