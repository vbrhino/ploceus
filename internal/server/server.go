// Package server is the web UI as it runs in the cluster.
package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/api"
	"github.com/vbrhino/ploceus/internal/audit"
	"github.com/vbrhino/ploceus/internal/catalog"
	"github.com/vbrhino/ploceus/internal/clean"
	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/ingresscontroller"
	"github.com/vbrhino/ploceus/internal/jobs"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/limits"
	"github.com/vbrhino/ploceus/internal/login"
	"github.com/vbrhino/ploceus/internal/machine"
	"github.com/vbrhino/ploceus/internal/people"
	"github.com/vbrhino/ploceus/internal/rights"
	"github.com/vbrhino/ploceus/internal/ui"
)

// Run serves until it is told to stop, and then finishes the requests in progress.
func Run() error {
	if !kube.InCluster() { // it listens to everybody: only in the cluster, where a network policy keeps every pod out
		return errors.New("server runs inside the cluster; on your machine: ploceus ui")
	}
	pods, err := podRange()
	if err != nil {
		return err
	}
	inside, err := insideRanges()
	if err != nil {
		return err
	}
	around, err := machine.Address()
	if err != nil {
		return err
	}
	if _, err := ingresscontroller.Here(); err != nil { // each new environment reads it: a wrong one is said now
		return err
	}
	log := audit.New(os.Stdout)
	service, err := service(log)
	if err != nil {
		return err
	}
	pages, err := handler(service, pods, inside)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serve(ctx, doorsOf(pages), log, service.Closer(), service.Rights(), &limits.Writer{People: service.People}, service.Organisations, around, &first{settings: service.Login, people: service.People, log: log}, 2*time.Second)
}

// podRange is that of the cluster, as the chart gives it; none without it.
func podRange() (netip.Prefix, error) {
	given := os.Getenv("PLOCEUS_PODS")
	if given == "" {
		return netip.Prefix{}, nil
	}
	pods, err := netip.ParsePrefix(given)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("PLOCEUS_PODS, the setting network.pods of the chart, is %q and no range such as 10.244.0.0/16", given)
	}
	return pods, nil
}

// insideRanges are the other ranges that the chart gives as inside the cluster, written as the server compares them.
func insideRanges() ([]netip.Prefix, error) {
	given := os.Getenv("PLOCEUS_INSIDE")
	if given == "" {
		return nil, nil
	}
	var inside []netip.Prefix
	for _, item := range strings.Split(given, ",") {
		wrong := func(why string) ([]netip.Prefix, error) {
			return nil, fmt.Errorf("PLOCEUS_INSIDE, the setting network.inside of the chart, has %q, %s", item, why)
		}
		p, err := netip.ParsePrefix(item)
		if err != nil {
			return wrong("which is no range such as 10.0.0.0/24")
		}
		if p != p.Masked() {
			return wrong("which has bits outside its mask: the range is " + p.Masked().String())
		}
		if p.Addr().Is4In6() { // a sender is judged as IPv4, so its range is too
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		if p.Bits() == 0 { // after the line above: ::ffff:0:0/96 is every IPv4 address
			return wrong("which holds everybody: nobody could sign in")
		}
		inside = append(inside, p)
	}
	return inside, nil
}

// handler answers at the address of the settings: with a name for a host at that host alone, else at this machine.
func handler(service *api.Service, pods netip.Prefix, inside []netip.Prefix) (http.Handler, error) {
	return ui.ClusterHandler(service, true, pods, inside...)
}

// service is what the server answers with: it lets in who signed in, as the settings and the people say.
func service(log *audit.Log) (*api.Service, error) {
	k, err := kube.Admin()
	// The server has no right to the trial create by which the cluster tells its time.
	k.Steady, k.OwnClock, k.Limit = true, true, kube.RunLimit
	return &api.Service{Audit: log, Limit: k.Limit, Copies: os.Getenv("PLOCEUS_COPIES") == "true", Organisations: &catalog.Organisations{}, Login: login.Mounted, People: &people.Cache{K: k}, Cluster: func() (string, string, string, string, error) {
		return cluster(os.Getenv("PLOCEUS_CLUSTER_ADDRESS"), authorityFile)
	}}, err
}

// authorityFile is where a pod has the certificate of the authority of its API server.
const authorityFile = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"

// cluster is what a command line is told of the cluster: the address is a setting, the authority the pod has, and the
// scheme and the port those of the addresses that the server shows. A scheme that is neither http nor https is not
// told.
func cluster(address, file string) (addr, authority, scheme, port string, err error) {
	if address == "" {
		return "", "", "", "", errors.New("no command line can sign in here yet: an admin sets cluster.address in the values of the chart")
	}
	certificate, wrong := os.ReadFile(file)
	if wrong == nil && !strings.Contains(string(certificate), "-----BEGIN CERTIFICATE-----") {
		wrong = errors.New("no certificate in it")
	}
	if wrong != nil {
		return "", "", "", "", api.Untold{Said: "the server can't read the authority of its cluster; an admin looks at the account of its pod",
			Why: fmt.Errorf("the authority of the cluster, %s: %w", file, wrong)}
	}
	scheme = config.Scheme
	if scheme != "http" && scheme != "https" {
		scheme = ""
	}
	return address, string(certificate), scheme, config.HTTPPort, nil
}

// serve works and listens once the fence stands, and until ctx ends.
func serve(ctx context.Context, at doors, log *audit.Log, closer *clean.Closer, writer *rights.Writer, memory *limits.Writer, organisations *catalog.Organisations, around netip.AddrPort, admin *first, every time.Duration) error {
	k, err := kube.Admin()
	if err != nil {
		return err
	}
	if !fence(ctx, k, every, os.Stderr) {
		return nil
	}
	go log.Keep(ctx)
	go jobs.Tend(ctx, os.Stderr)
	go clean.Tend(ctx, os.Stderr, closer)
	go rights.Tend(ctx, os.Stderr, writer) // a loop of its own: a pass of a clean-up can make many deletions
	go admin.tend(ctx, os.Stderr)
	go limits.Tend(ctx, os.Stderr, memory)
	go machine.Tend(ctx, os.Stderr, around)
	go catalog.Tend(ctx, os.Stderr, organisations)
	return at.answer(ctx)
}
