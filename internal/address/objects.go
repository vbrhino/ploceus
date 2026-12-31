package address

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

type backend struct{ Service *struct{ Name string } }

type ingress struct {
	Metadata meta
	Spec     struct {
		DefaultBackend *backend
		Rules          []struct {
			Host string
			HTTP *struct {
				Paths []struct {
					Path    *string
					Backend backend
				}
			}
		}
		TLS []struct{ Hosts []string }
	}
}

func (l *look) ingresses() {
	for _, i := range list[ingress](l, l.k, "the Ingresses", "ingresses.networking.k8s.io", "--all-namespaces") {
		if ofTheServer(i) {
			continue
		}
		why := l.takenBy(i)
		todo := "delete it, or give each rule a host of its own that isn't the address, above it or below it, plain paths and no defaultBackend"
		if ns := i.Metadata.Namespace; l.guarded(ns) && l.domain != "" {
			why = append(why, refused(i, "-"+ns+"."+l.domain)...)
			todo = "delete it, or make it one that the API server takes, with hosts <name>-" + ns + "." + l.domain + ": see \"Which hosts an Ingress takes\" in the guide"
		}
		l.name("Ingress", i.Metadata, why, todo)
	}
}

// ofTheServer says whether this is the Ingress of the address itself.
func ofTheServer(i ingress) bool {
	var backends []backend
	if i.Spec.DefaultBackend != nil {
		backends = append(backends, *i.Spec.DefaultBackend)
	}
	for _, r := range i.Spec.Rules {
		if r.HTTP != nil {
			for _, p := range r.HTTP.Paths {
				backends = append(backends, p.Backend)
			}
		}
	}
	return i.Metadata.Namespace == system && len(backends) > 0 &&
		!slices.ContainsFunc(backends, func(b backend) bool { return b.Service == nil || b.Service.Name != "server" })
}

// takenBy says how an Ingress of any namespace gets requests for the address.
func (l *look) takenBy(i ingress) (why []string) {
	if i.Spec.DefaultBackend != nil {
		why = append(why, "has a defaultBackend, which answers for every host")
	}
	for _, r := range i.Spec.Rules {
		if r.HTTP != nil {
			for _, p := range r.HTTP.Paths {
				if p.Path != nil && !plainPath.MatchString(*p.Path) {
					why = add(why, "has a path with other characters than letters, digits and . _ ~ / -")
				}
			}
		}
		h := host(r.Host)
		rest, wildcard := strings.CutPrefix(h, "*.")
		label, under := strings.CutSuffix(l.host, "."+rest)
		switch {
		case h == "":
			why = add(why, "has a rule without a host, which answers for every host")
		case h == l.host:
			why = add(why, "takes the host of the address")
		// Traefik takes one label for the star of an Ingress.
		case wildcard && under && !strings.Contains(label, "."):
			why = add(why, "has a wildcard "+h+" that covers the address")
		case strings.HasSuffix(h, "."+l.host):
			why = add(why, "takes "+h+", a name below the address")
		}
	}
	return why
}

func add(why []string, reason string) []string {
	if slices.Contains(why, reason) {
		return why
	}
	return append(why, reason)
}

// The rules of the policy ploceus-ingresses, in its words; the chart has them in environments.yaml.
var (
	ownName     = regexp.MustCompile(`^[a-z0-9-]+$`)
	plainPath   = regexp.MustCompile(`^/[A-Za-z0-9._~/-]*$`)
	annotations = map[string][]string{
		"traefik.ingress.kubernetes.io/router.entrypoints": {"web", "websecure", "web,websecure", "websecure,web"},
		"traefik.ingress.kubernetes.io/router.tls":         {"true", "false"},
	}
)

// refused is what ploceus-ingresses would say now of an Ingress of an environment or of the shared infra, beside a defaultBackend, a rule
// without a host and a path, which are named for every namespace.
func refused(i ingress, ending string) (why []string) {
	own := func(h string) bool {
		name, ok := strings.CutSuffix(h, ending)
		return ok && ownName.MatchString(name)
	}
	for _, r := range i.Spec.Rules {
		if r.Host != "" && !own(r.Host) {
			why = add(why, fmt.Sprintf("has the host %s, which is none of its environment", r.Host))
		}
	}
	for _, t := range i.Spec.TLS {
		if len(t.Hosts) == 0 || slices.ContainsFunc(t.Hosts, func(h string) bool { return !own(h) }) {
			why = add(why, "has tls that names no host, or one that is none of its environment")
		}
	}
	var keys []string
	for key, value := range i.Metadata.Annotations {
		if strings.HasPrefix(key, "traefik.ingress.kubernetes.io/") && !slices.Contains(annotations[key], value) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		if annotations[key] == nil {
			why = append(why, "has the annotation "+key+", which isn't taken")
		} else {
			why = append(why, "has the annotation "+key+" with a value that isn't taken")
		}
	}
	return why
}

// servesIngress says whether a Service with this selector sends to pods of the ingress controller. The labels of the
// setting are those of pods: a selector may have fewer, or others that the pods have.
func (l *look) servesIngress(ns string, selector map[string]string) bool {
	if l.controller == nil || ns != l.controller.Namespace || len(selector) == 0 {
		return false
	}
	return slices.ContainsFunc(l.ingressPods, func(labels map[string]string) bool {
		for key, value := range selector {
			if got, has := labels[key]; !has || got != value {
				return false
			}
		}
		return true
	})
}

type service struct {
	Metadata meta
	Spec     struct {
		Type                  string
		ExternalIPs           []string
		ExternalTrafficPolicy string
		Selector              map[string]string
	}
}

// passesOn names a Service of the ingress controller that hides who asks.
func (l *look) passesOn(s service) {
	if l.servesIngress(s.Metadata.Namespace, s.Spec.Selector) &&
		(s.Spec.Type == "LoadBalancer" || s.Spec.Type == "NodePort") && s.Spec.ExternalTrafficPolicy != "Local" {
		l.name("Service", s.Metadata, []string{"doesn't have externalTrafficPolicy Local, so the address can't tell who asks"},
			"set it, on k3s in the HelmChartConfig traefik")
	}
}

// services names those of environments that the policy ploceus-services would refuse now, and a Traefik that doesn't
// pass on who asks.
func (l *look) services() {
	for _, s := range list[service](l, l.k, "the Services", "services", "--all-namespaces") {
		l.passesOn(s)
		if !l.environments[s.Metadata.Namespace] {
			continue
		}
		var why []string
		if len(s.Spec.ExternalIPs) > 0 {
			why = append(why, "has externalIPs "+strings.Join(s.Spec.ExternalIPs, ", "))
		}
		if s.Spec.Type != "ClusterIP" && s.Spec.Type != "ExternalName" {
			why = append(why, "is of type "+s.Spec.Type)
		}
		l.name("Service", s.Metadata, why, "delete it, or make it a ClusterIP without externalIPs")
	}
}

type container struct {
	Name            string
	SecurityContext struct {
		Capabilities struct{ Add, Drop []string }
	}
}

type pod struct {
	Metadata meta
	Spec     struct{ Containers, InitContainers, EphemeralContainers []container }
	Status   struct{ Phase string }
}

// keepsRaw says whether the policy ploceus-pods would refuse this container: it asks for NET_RAW, or doesn't drop it.
func keepsRaw(c container) (keeps, asks bool) {
	capabilities := c.SecurityContext.Capabilities
	asks = slices.ContainsFunc(capabilities.Add, func(a string) bool {
		return slices.Contains([]string{"NET_RAW", "CAP_NET_RAW", "ALL"}, strings.ToUpper(a))
	})
	dropped := slices.Contains(capabilities.Drop, "NET_RAW") || slices.Contains(capabilities.Drop, "ALL")
	return asks || !dropped, asks
}

// pods names those of environments and of the shared infra that run with NET_RAW: what was made before the webhook took
// it.
func (l *look) pods() {
	for _, p := range list[pod](l, l.k, "the pods", "pods", "--all-namespaces") {
		if !l.guarded(p.Metadata.Namespace) || p.Status.Phase == "Succeeded" || p.Status.Phase == "Failed" {
			continue
		}
		var names []string
		asked := false
		for _, c := range slices.Concat(p.Spec.Containers, p.Spec.InitContainers, p.Spec.EphemeralContainers) {
			keeps, asks := keepsRaw(c)
			if keeps {
				names = append(names, c.Name)
			}
			asked = asked || asks
		}
		if len(names) == 0 {
			continue
		}
		todo := startAgain(p.Metadata)
		if asked {
			todo = "take NET_RAW and ALL out of capabilities.add where it is made; " + todo
		}
		l.name("Pod", p.Metadata, []string{"has NET_RAW in " + strings.Join(names, ", ")}, todo)
	}
}

// startAgain says how a pod comes to start anew, by what made it. Ploceus restarts nothing.
func startAgain(m meta) string {
	if len(m.OwnerReferences) == 0 {
		return "it has no controller: delete it and make it again"
	}
	owner := m.OwnerReferences[0]
	for _, o := range m.OwnerReferences {
		if o.Controller {
			owner = o
		}
	}
	kind, name := strings.ToLower(owner.Kind), owner.Name
	if hash := m.Labels["pod-template-hash"]; owner.Kind == "ReplicaSet" && hash != "" {
		if deployment, ok := strings.CutSuffix(name, "-"+hash); ok {
			kind, name = "deployment", deployment
		}
	}
	switch kind {
	case "deployment", "statefulset", "daemonset":
		return fmt.Sprintf("start it again: kubectl -n %s rollout restart %s/%s", m.Namespace, kind, name)
	case "job":
		return "its Job " + name + " makes a new pod at its next run"
	}
	return fmt.Sprintf("delete it, and %s %s makes a new one", owner.Kind, owner.Name)
}
