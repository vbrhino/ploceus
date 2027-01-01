// Package readiness says what in a cluster is in the way of an installation with given values of the chart. It only
// gets, and asks no Secret.
package readiness

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/vbrhino/ploceus/internal/address"
	"github.com/vbrhino/ploceus/internal/kube"
)

// The versions 1.oldest to 1.newest are those that are tested, as the matrix of .github/workflows/test.yaml has them.
const oldest, newest = 30, 37

const secretStores = "clustersecretstores.external-secrets.io"

// report is what was found: in the way, not read, and worth a word without being in the way.
type report struct{ found, unread, remarks []string }

func (r *report) add(o report) {
	r.found = append(r.found, o.found...)
	r.unread = append(r.unread, o.unread...)
	r.remarks = append(r.remarks, o.remarks...)
}

func line(format string, args ...any) []string {
	return []string{kube.OneLine(fmt.Sprintf(format, args...), 1000)}
}

type object struct {
	Metadata struct {
		Name, Namespace string
		Labels          map[string]string
		Annotations     map[string]string
	}
}

type storageClass struct {
	object
	Provisioner, VolumeBindingMode, ReclaimPolicy string
}

type pod struct {
	object
	Spec   struct{ HostNetwork bool }
	Status struct {
		Phase, PodIP string
		PodIPs       []struct{ IP string }
	}
}

type apiService struct {
	object
	Status struct {
		Conditions []struct{ Type, Status string }
	}
}

// Check writes what is in the way of an installation with the values of the file, and fails when there is anything, or
// when something couldn't be read.
func Check(out io.Writer, valuesFile string) error {
	s, err := readValues(valuesFile)
	if err != nil {
		return err
	}
	k, err := kube.Admin()
	if err != nil {
		return fmt.Errorf("cluster check is for cluster admins: %w", err)
	}
	k.Limit = kube.RunLimit
	// Reads the kubeconfig and asks nothing.
	server, err := k.Run(nil, "config", "view", "--minify", "-o", "jsonpath={.clusters[0].cluster.server}")
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "API server:", kube.OneLine(server, 300))

	var all report
	all.add(browsers(s))
	all.add(askVersion(k))
	all.add(askStorage(k, s))
	all.add(askPods(k, s.pods))
	found, unread := address.Controller(k, s.ingress)
	all.add(report{found: found, unread: unread})
	all.add(askSecretStore(k, s.secretStore))
	all.add(askMetrics(k))

	for _, l := range slices.Concat(all.found, all.unread) {
		fmt.Fprintln(out, l)
	}
	for _, l := range all.remarks {
		fmt.Fprintln(out, "remark:", l)
	}
	if len(all.found) == 0 && len(all.unread) == 0 {
		fmt.Fprintln(out, "nothing is in the way of an installation")
	}
	fmt.Fprint(out, `not seen here: whether network policies hold and builds find names: after the installation, helm test, see "Install with the chart" in the guide
not seen here: whether the nodes can pull the image and may run the privileged builder: kubectl -n ploceus-system get pods
not seen here: which Secrets are missing: ploceus server secrets
`)
	switch {
	case len(all.found) > 0:
		return fmt.Errorf("not ready for an installation: %d in the way", len(all.found))
	case len(all.unread) > 0:
		return errors.New("not all of the cluster could be read")
	}
	return nil
}

// httpsOnly are the top-level domains whose names browsers open over https alone, on any port, whatever the scheme says.
var httpsOnly = []string{"dev", "app"}

// browsers gives a remark when the environments under the domain can't be opened: with a scheme other than https and a
// domain whose last label is one of those, browsers refuse http. Capitals and a dot at the end don't matter.
func browsers(s settings) report {
	if s.scheme == "https" {
		return report{}
	}
	name := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s.domain)), ".")
	i := strings.LastIndexByte(name, '.')
	last := name[i+1:]
	if !slices.Contains(httpsOnly, last) {
		return report{}
	}
	return report{remarks: line("domain %s: browsers open names under .%s over https alone, so nobody can open an environment: set scheme to https", s.domain, last)}
}

func unread(what string, err error) report {
	return report{unread: line("couldn't read %s: %v", what, err)}
}

// get reads a list. An answer without one is no empty list.
func get[T any](k kube.Cluster, args ...string) ([]T, error) {
	var got struct{ Items *[]T }
	if err := k.Get(&got, args...); err != nil {
		return nil, err
	}
	if got.Items == nil {
		return nil, errors.New("the answer has no list")
	}
	return *got.Items, nil
}

func askVersion(k kube.Cluster) report {
	const what = "the version of the API server"
	var got struct {
		ServerVersion *struct{ Major, Minor string }
	}
	raw, err := k.Run(nil, "version", "-o", "json")
	if err == nil {
		err = json.Unmarshal([]byte(raw), &got)
	}
	switch {
	case err != nil:
		return unread(what, err)
	case got.ServerVersion == nil:
		return unread(what, errors.New("the answer has none"))
	}
	return version(got.ServerVersion.Major, got.ServerVersion.Minor)
}

// version judges what the API server says; a managed cluster can have "34+" for minor.
func version(major, minor string) report {
	a, errMajor := strconv.Atoi(major)
	b, errMinor := strconv.Atoi(strings.TrimRight(minor, "+"))
	switch {
	case errMajor != nil || errMinor != nil:
		return unread("the version of the API server", fmt.Errorf("it says %q.%q", major, minor))
	case a < 1 || a == 1 && b < oldest:
		return report{found: line("Kubernetes %d.%d: below 1.%d; upgrade the cluster", a, b, oldest)}
	case a > 1 || b > newest:
		return report{remarks: line("Kubernetes %d.%d: above 1.%d, not tested", a, b, newest)}
	}
	return report{}
}

func askStorage(k kube.Cluster, s settings) report {
	if s.class == "" {
		return storage(s, nil)
	}
	classes, err := get[storageClass](k, "storageclasses.storage.k8s.io")
	if err != nil {
		return unread("the StorageClasses", err)
	}
	return storage(s, classes)
}

func storage(s settings, classes []storageClass) report {
	const todo = "name one that exists and leave storage.provisioner empty"
	if s.class == "" {
		return report{found: line("storage.class is empty; %s", todo)}
	}
	i := slices.IndexFunc(classes, func(c storageClass) bool { return c.Metadata.Name == s.class })
	switch {
	case s.provisioner != "":
		if i >= 0 && !ofThisRelease(classes[i].object) {
			return report{found: line("StorageClass %s: is there, not made by the release ploceus in ploceus-system, and storage.provisioner is set; %s", s.class, todo)}
		}
		return report{}
	case i < 0:
		return report{found: line("StorageClass %s: isn't there and storage.provisioner is empty; %s", s.class, todo)}
	}
	var r report
	// Left out, the API server takes Immediate and Delete.
	if classes[i].VolumeBindingMode != "WaitForFirstConsumer" {
		r.remarks = line("StorageClass %s: volumeBindingMode isn't WaitForFirstConsumer, so a disk can be made where its pod can't run", s.class)
	}
	if p := classes[i].ReclaimPolicy; p != "" && p != "Delete" {
		r.remarks = append(r.remarks, line("StorageClass %s: reclaimPolicy isn't Delete, so the volumes of a deleted environment stay", s.class)...)
	}
	return r
}

// ofThisRelease says whether "helm upgrade --install ploceus -n ploceus-system" takes the object as its own: Helm refuses
// one that another release made.
func ofThisRelease(o object) bool {
	m := o.Metadata
	return m.Labels["app.kubernetes.io/managed-by"] == "Helm" &&
		m.Annotations["meta.helm.sh/release-name"] == "ploceus" && m.Annotations["meta.helm.sh/release-namespace"] == "ploceus-system"
}

func askPods(k kube.Cluster, pods netip.Prefix) report {
	if !pods.IsValid() {
		return outside(pods, nil)
	}
	all, err := get[pod](k, "pods", "--all-namespaces")
	if err != nil {
		return unread("the pods", err)
	}
	return outside(pods, all)
}

// outside counts the pods on the network of the cluster whose addresses aren't in the range. In a cluster with two
// families a pod has an address of each, and only that of the family of the range counts.
func outside(pods netip.Prefix, all []pod) report {
	const todo = "the range of the pods of this cluster"
	if !pods.IsValid() {
		return report{found: line("network.pods is empty; set it to %s", todo)}
	}
	count, first := 0, ""
	for _, p := range all {
		if p.Spec.HostNetwork || p.Status.Phase != "Running" {
			continue
		}
		var ips []string
		for _, ip := range p.Status.PodIPs {
			ips = append(ips, ip.IP)
		}
		if len(ips) == 0 && p.Status.PodIP != "" {
			ips = []string{p.Status.PodIP}
		}
		same, out := false, false
		for _, ip := range ips {
			at, err := netip.ParseAddr(ip)
			if err == nil && at.Is4() == pods.Addr().Is4() {
				same, out = true, out || !pods.Contains(at)
			}
		}
		if len(ips) == 0 || same && !out {
			continue
		}
		if count++; first == "" {
			first = p.Metadata.Namespace + "/" + p.Metadata.Name
		}
	}
	if count == 0 {
		return report{}
	}
	return report{found: line("network.pods %s: %d of the pods that run have an address outside it, such as %s; set it to %s", pods, count, first, todo)}
}

func askSecretStore(k kube.Cluster, name string) report {
	if name == "" {
		return report{}
	}
	crds, err := get[object](k, "customresourcedefinitions.apiextensions.k8s.io", "--field-selector", "metadata.name="+secretStores)
	if err != nil {
		return unread("whether External Secrets is there", err)
	}
	if len(crds) == 0 {
		return secretStore(name, false, nil)
	}
	stores, err := get[object](k, secretStores)
	if err != nil {
		return unread("the ClusterSecretStores", err)
	}
	return secretStore(name, true, stores)
}

func secretStore(name string, installed bool, stores []object) report {
	const todo = "or leave environments.secretStore empty"
	switch {
	case !installed:
		return report{found: line("environments.secretStore %s: External Secrets isn't there; install it, %s", name, todo)}
	case !slices.ContainsFunc(stores, func(o object) bool { return o.Metadata.Name == name }):
		return report{found: line("environments.secretStore %s: there is no ClusterSecretStore of that name; make it, %s", name, todo)}
	}
	return report{}
}

func askMetrics(k kube.Cluster) report {
	all, err := get[apiService](k, "apiservices.apiregistration.k8s.io", "--field-selector", "metadata.name=v1beta1.metrics.k8s.io")
	if err != nil {
		return unread("whether metrics.k8s.io is served", err)
	}
	return metrics(all)
}

func metrics(all []apiService) report {
	for _, a := range all {
		for _, c := range a.Status.Conditions {
			if c.Type == "Available" && c.Status == "True" {
				return report{}
			}
		}
	}
	return report{remarks: line("metrics.k8s.io isn't served: the page shows no use of CPU and memory")}
}
