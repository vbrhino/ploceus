package address

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// routeKinds are the other objects that give a host to a Service, by their API groups.
var routeKinds = []struct{ group, resource string }{
	{"traefik.io", "ingressroutes"},
	{"traefik.io", "ingressroutetcps"},
	{"traefik.containo.us", "ingressroutes"},
	{"traefik.containo.us", "ingressroutetcps"},
	{"gateway.networking.k8s.io", "gateways"},
	{"gateway.networking.k8s.io", "httproutes"},
	{"gateway.networking.k8s.io", "grpcroutes"},
	{"gateway.networking.k8s.io", "tlsroutes"},
	{"gateway.networking.k8s.io", "tcproutes"},
}

type route struct {
	Kind     string
	Metadata meta
	Spec     struct {
		EntryPoints []string
		Routes      []struct{ Match string }
		Listeners   []struct {
			Hostname string
			Port     int
		}
		Hostnames []string
	}
}

func (l *look) routes() {
	// A part of the answer comes with the error when one group can't be asked.
	kinds, err := l.k.Run(nil, "api-resources", "-o", "name")
	if err != nil {
		l.missed("all kinds of objects of this cluster", err)
	}
	there := strings.Fields(kinds)
	for _, k := range routeKinds {
		full := k.resource + "." + k.group
		if !slices.Contains(there, full) {
			continue
		}
		for _, r := range list[route](l, l.k, "the "+full, full, "--all-namespaces") {
			switch {
			case l.environments[r.Metadata.Namespace]:
				l.name(r.Kind, r.Metadata, []string{"is a route of an environment, which no rule on hosts holds"},
					"delete it; an environment gets its address by an Ingress")
			case l.inTheWay(k.resource, r):
				l.name(r.Kind, r.Metadata, []string{"can take requests for the address"},
					"delete it, name only other hosts in it, or put it on another entry point than web and websecure")
			}
		}
	}
}

// inTheWay says whether a route outside environments listens where the address is, for more than other hosts.
func (l *look) inTheWay(resource string, r route) bool {
	switch resource {
	case "ingressroutes", "ingressroutetcps":
		web := len(r.Spec.EntryPoints) == 0 || slices.ContainsFunc(r.Spec.EntryPoints, func(e string) bool {
			return strings.EqualFold(e, "web") || strings.EqualFold(e, "websecure")
		})
		other := len(r.Spec.Routes) > 0
		for _, rule := range r.Spec.Routes {
			other = other && l.otherHosts(rule.Match)
		}
		return web && !other
	case "gateways":
		for _, listener := range r.Spec.Listeners {
			onWeb := l.web == nil || l.web[listener.Port] || listener.Port == 80 || listener.Port == 443
			if onWeb && (listener.Hostname == "" || l.covers(listener.Hostname)) {
				return true
			}
		}
		return false
	}
	return len(r.Spec.Hostnames) == 0 || slices.ContainsFunc(r.Spec.Hostnames, l.covers)
}

// covers says whether a host of Gateway, or of a rule of Traefik, is the address or below it. The star of Gateway
// stands for any number of labels.
func (l *look) covers(name string) bool {
	name = host(name)
	rest, wildcard := strings.CutPrefix(name, "*.")
	return name == "*" || name == l.host || strings.HasSuffix(name, "."+l.host) || wildcard && strings.HasSuffix(l.host, "."+rest)
}

const (
	quoted  = "(?:`[^`]*`|\"[^\"\\\\]*\")"
	matcher = `(\w+)\(\s*(` + quoted + `(?:\s*,\s*` + quoted + `)*)\s*\)`
)

var (
	// A rule of matchers that all have to hold: no "or", no "not", no brackets around them.
	all      = regexp.MustCompile(`^\s*` + matcher + `(?:\s*&&\s*` + matcher + `)*\s*$`)
	each     = regexp.MustCompile(matcher)
	argument = regexp.MustCompile(quoted)
	literal  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// otherHosts says whether a rule of Traefik is plainly only for other hosts than the address. In doubt it isn't.
func (l *look) otherHosts(rule string) bool {
	if !all.MatchString(rule) {
		return false
	}
	named := false
	for _, m := range each.FindAllStringSubmatch(rule, -1) {
		if m[1] != "Host" && m[1] != "HostSNI" {
			continue
		}
		for _, a := range argument.FindAllString(m[2], -1) {
			name := a[1 : len(a)-1]
			if !literal.MatchString(name) || l.covers(name) {
				return false
			}
			named = true
		}
	}
	return named
}

var errNoTraefik = errors.New("there is no Traefik there: its Deployment or DaemonSet has to have ingress.labels itself, as its pods")

var entryPointPort = regexp.MustCompile(`^entrypoints\.(web|websecure)\.address=.*:(\d+)(/tcp)?$`)

func (l *look) traefikSettings() string {
	return "the settings of Traefik, in the arguments of its container in " + l.controller.Namespace
}

// traefik names Traefik when an ExternalName Service can be a backend of it: a route then reaches another environment,
// or the server; and when its pods lack the labels of the setting. It also reads the ports of web and websecure. It
// says whether the list that was read is empty.
func (l *look) traefik() (none bool) {
	type workload struct {
		Kind     string
		Metadata meta
		Spec     struct {
			Template struct {
				Metadata meta
				Spec     struct {
					Containers []struct {
						Name          string
						Command, Args []string
					}
				}
			}
		}
	}
	if l.controller == nil {
		return false
	}
	what := l.traefikSettings()
	found := list[workload](l, l.k.In(l.controller.Namespace), what, "deployments,daemonsets", "-l", l.controller.Selector())
	read := false
	ports := map[string]int{}
	for _, w := range found {
		l.ingressPods = append(l.ingressPods, w.Spec.Template.Metadata.Labels)
		if !hasAll(w.Spec.Template.Metadata.Labels, l.controller.Labels) {
			l.name(w.Kind, w.Metadata, []string{"has ingress.labels but its pods don't, so no environment lets them in and no address works"},
				"give the pods of its template these labels")
		}
		for _, c := range w.Spec.Template.Spec.Containers {
			if c.Name != "traefik" && len(w.Spec.Template.Spec.Containers) > 1 {
				continue
			}
			read = true
			var why []string
			for _, a := range slices.Concat(c.Command, c.Args) {
				option := strings.ToLower(strings.TrimLeft(a, "-"))
				if m := entryPointPort.FindStringSubmatch(option); m != nil {
					ports[m[1]], _ = strconv.Atoi(m[2])
				}
				if allowsExternalNames(option) {
					why = append(why, "has "+a)
				}
			}
			l.name(w.Kind, w.Metadata, why, "take that out of Traefik's settings; on k3s they are in the HelmChartConfig traefik")
		}
	}
	// A workload whose container isn't recognised is there: what it is set to stays unknown.
	if !read && len(found) > 0 {
		l.missed(what, errNoTraefik)
	}
	if len(ports) == 2 {
		l.web = map[int]bool{ports["web"]: true, ports["websecure"]: true}
	}
	return found != nil && len(found) == 0
}

func hasAll(labels, want map[string]string) bool {
	for key, value := range want {
		if got, has := labels[key]; !has || got != value {
			return false
		}
	}
	return true
}

// allowsExternalNames says whether an argument, in lower case and without dashes before it, turns the option on.
func allowsExternalNames(option string) bool {
	name, value, given := strings.Cut(option, "=")
	if name != "providers.kubernetesingress.allowexternalnameservices" && name != "providers.kubernetescrd.allowexternalnameservices" {
		return false
	}
	on, err := strconv.ParseBool(value)
	return !given || err != nil || on
}
