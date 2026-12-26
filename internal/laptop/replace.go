package laptop

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/lease"
	"github.com/vbrhino/ploceus/internal/relay"
)

const relayState = "ploceus-relay" // ConfigMap in the shared namespace that names the image of the relay

var (
	stopTimeout   = 5 * time.Minute // for the pods of the original
	returnTimeout = 90 * time.Second
	linkTimeout   = 2 * time.Minute
)

type containerPort struct {
	Name          string
	ContainerPort int
	Protocol      string
}

// original is what the relay has to know of the workload it stands in for.
type original struct {
	Spec struct {
		Selector struct {
			MatchLabels      map[string]string
			MatchExpressions []struct {
				Key, Operator string
				Values        []string
			}
		}
		Template struct {
			Metadata struct{ Labels map[string]string }
			Spec     struct {
				Containers []struct{ Ports []containerPort }
			}
		}
	}
}

// selector finds the pods of the original, not those of its stand-in.
func (o original) selector() string {
	all := []string{"!" + kube.DevLabel}
	for _, key := range slices.Sorted(maps.Keys(o.Spec.Selector.MatchLabels)) {
		all = append(all, key+"="+o.Spec.Selector.MatchLabels[key])
	}
	for _, e := range o.Spec.Selector.MatchExpressions {
		switch e.Operator {
		case "Exists":
			all = append(all, e.Key)
		case "DoesNotExist":
			all = append(all, "!"+e.Key)
		default:
			all = append(all, e.Key+" "+strings.ToLower(e.Operator)+" ("+strings.Join(e.Values, ",")+")")
		}
	}
	return strings.Join(all, ",")
}

func (o original) selectedBy(s service) bool {
	for key, value := range s.Spec.Selector {
		if o.Spec.Template.Metadata.Labels[key] != value {
			return false
		}
	}
	return len(s.Spec.Selector) > 0
}

func isTCP(protocol string) bool { return protocol == "" || protocol == "TCP" }

// ports are those of the containers, and those that services send traffic to without the workload mentioning them.
func (o original) ports(services []service) (found []containerPort) {
	add := func(p containerPort) {
		if !isTCP(p.Protocol) || p.ContainerPort == 0 || slices.ContainsFunc(found, func(f containerPort) bool { return f.ContainerPort == p.ContainerPort }) {
			return
		}
		if slices.ContainsFunc(found, func(f containerPort) bool { return f.Name == p.Name }) {
			p.Name = ""
		}
		found = append(found, containerPort{Name: p.Name, ContainerPort: p.ContainerPort})
	}
	for _, c := range o.Spec.Template.Spec.Containers {
		for _, p := range c.Ports {
			add(p)
		}
	}
	for _, s := range services {
		if !o.selectedBy(s) {
			continue
		}
		for _, p := range s.Spec.Ports {
			if isTCP(p.Protocol) {
				add(containerPort{ContainerPort: p.inside(found)})
			}
		}
	}
	return found
}

// inside is the port in the pod that a port of a service leads to.
func (s servicePort) inside(named []containerPort) int {
	switch t := s.TargetPort.(type) {
	case float64:
		return int(t)
	case string:
		for _, p := range named {
			if p.Name == t {
				return p.ContainerPort
			}
		}
		return 0
	}
	return s.Port
}

// replacement is one run of a local program in the place of a workload.
type replacement struct {
	kube.Cluster
	lease.Holder
	original
	out     io.Writer
	image   string
	listen  []containerPort
	control int
	local   map[int]int    // port in the cluster -> port here
	here    map[string]int // "shop:80" -> port here
	byHand  bool           // somebody else starts the program, so ploceus can't stop it
	page    map[int]bool   // the program doesn't listen there

	mu      sync.Mutex
	renewed renewal // when the last successful renewal was sent
	command *guarded
}

func AddPort(ports map[int]int, text string) error {
	inside, local, _ := strings.Cut(text, ":")
	from, err1 := strconv.Atoi(inside)
	to, err2 := strconv.Atoi(local)
	if errors.Join(err1, err2) != nil || min(from, to) < 1 || max(from, to) > 65535 {
		return errors.New("use --port <port in the cluster>:<port here>, such as 8080:9090")
	}
	ports[from] = to
	return nil
}

func pick(all []kube.Workload, name string) (w, d *kube.Workload) {
	for i, o := range all {
		switch {
		case o.Metadata.Name == name && o.Stands() == "":
			w = &all[i]
		case o.Metadata.Name == lease.DevName(name) && o.Kind == "Deployment":
			d = &all[i]
		}
	}
	return w, d
}

// prepareReplace refuses what can't work before anything changes.
func prepareReplace(k kube.Cluster, out io.Writer, name string, command []string, moved map[int]int) (*replacement, error) {
	k.Steady = true
	host, _ := os.Hostname()
	unique := make([]byte, 8)
	if _, err := rand.Read(unique); err != nil {
		return nil, err
	}
	r := &replacement{Cluster: k, out: out, byHand: len(command) == 0, Holder: lease.Holder{Name: name, Session: lease.NewSession(time.Now(), cmp.Or(host, "unknown"), hex.EncodeToString(unique))}}
	if r.byHand {
		if c := ReadConnection(k.NS); c.Alive() { // Open would leave that connection to its owner, and nothing could cut it
			return nil, fmt.Errorf("%s is connected by process %d (ploceus connect or the UI); end that first, so that ploceus can close the connection itself", k.NS, c.PID)
		}
	} else {
		path, err := exec.LookPath(command[0])
		if err != nil {
			return nil, err
		}
		command[0] = path // the variables of the workload may hold another PATH
	}
	all, err := k.Workloads()
	if err != nil {
		return nil, err
	}
	w, _ := pick(all, name)
	same := 0
	var names []string
	for _, o := range all {
		if o.Stands() == "" {
			names = append(names, o.Metadata.Name)
		}
		if o.Metadata.Name == name {
			same++
		}
	}
	switch {
	case w == nil:
		return nil, fmt.Errorf("%q does not run in %s; choose one of %s", name, k.NS, strings.Join(names, ", "))
	case same > 1:
		return nil, fmt.Errorf("%s is both a Deployment and a StatefulSet; that can't be replaced", name)
	case w.Infra():
		return nil, fmt.Errorf("%s is infra, which others in the environment use; it can't be replaced", name)
	case w.ReplacedBy() != "":
		return nil, lease.ReplacedError(*w)
	case len(lease.DevName(name)) > 63:
		return nil, fmt.Errorf("%s is too long a name: its stand-in is called %s and 63 characters is the limit", name, lease.DevName(name))
	}
	if err := k.Get(&r.original, w.Kind, name); err != nil {
		return nil, err
	}
	var services struct{ Items []service }
	if err := k.Get(&services, "services"); err != nil {
		return nil, err
	}
	var cm struct{ Data map[string]string }
	if err := k.In(kube.SharedNS).Get(&cm, "configmap", relayState); err != nil {
		return nil, fmt.Errorf("the image of the relay: %w", err)
	}
	if cm.Data["image"] == "" {
		return nil, fmt.Errorf("ConfigMap %s in %s doesn't say which image the relay has", relayState, kube.SharedNS)
	}
	r.image, r.listen = cm.Data["image"], r.ports(services.Items)
	if r.byHand && len(r.listen) == 0 {
		return nil, fmt.Errorf("%s has no TCP port; ploceus can't see when your program ends. Use -- <command>", name)
	}
	r.page = pagePorts()
	return r, r.assignPorts(services.Items, moved, isFree)
}

func (r *replacement) assignPorts(services []service, moved map[int]int, free func(int) bool) error {
	r.local, r.here, r.control = map[int]int{}, map[string]int{}, 39517
	taken := map[int]bool{}
	for _, p := range r.listen {
		to := cmp.Or(moved[p.ContainerPort], p.ContainerPort)
		if taken[to] {
			return fmt.Errorf("two ports of %s lead to localhost:%d; use --port to separate them", r.Name, to)
		}
		if r.page[to] {
			return fmt.Errorf("your program can't listen on localhost:%d, the port of the address of the server; use --port %d:<another port>", to, p.ContainerPort)
		}
		if !free(to) {
			return fmt.Errorf("your program has to listen on localhost:%d, but that is in use or not allowed; end what uses it (ploceus connect?) or use --port %d:<another port>", to, p.ContainerPort)
		}
		r.local[p.ContainerPort], taken[to] = to, true
	}
	for _, port := range slices.Sorted(maps.Keys(moved)) {
		if r.local[port] == 0 {
			return fmt.Errorf("%s has no port %d", r.Name, port)
		}
	}
	for r.local[r.control] != 0 {
		r.control++
	}
	for _, s := range services {
		for _, p := range s.Spec.Ports {
			if to := r.local[p.inside(r.listen)]; r.selectedBy(s) && isTCP(p.Protocol) && to > 0 {
				r.here[portKey(s.Metadata.Name, p.Port)] = to
			}
		}
	}
	return nil
}

// standIn is dev-W: a relay with the labels and ports of the original, so its services find it.
func (r *replacement) standIn(w kube.Workload, version string) map[string]any {
	labels := map[string]string{kube.DevLabel: r.Name}
	maps.Copy(labels, r.original.Spec.Template.Metadata.Labels)
	mine := map[string]string{kube.DevLabel: r.Name}
	args := []string{"relay", strconv.Itoa(r.control)}
	ports := []any{}
	low := false
	for _, p := range r.listen {
		args = append(args, strconv.Itoa(p.ContainerPort))
		port := map[string]any{"containerPort": p.ContainerPort}
		if p.Name != "" {
			port["name"] = p.Name
		}
		ports, low = append(ports, port), low || p.ContainerPort < 1024
	}
	security := map[string]any{"runAsNonRoot": true, "runAsUser": 65534, "seccompProfile": map[string]any{"type": "RuntimeDefault"}}
	if low {
		security["sysctls"] = []any{map[string]any{"name": "net.ipv4.ip_unprivileged_port_start", "value": "0"}}
	}
	meta := map[string]any{"name": lease.DevName(r.Name), "annotations": map[string]string{kube.SessionKey: r.Session, lease.HeartbeatKey: "1"}}
	if version != "" {
		meta["resourceVersion"] = version
	}
	own := map[string]string{kube.DevLabel: r.Name}
	if v := w.Metadata.Labels[kube.AwakeLabel]; v != "" {
		own[kube.AwakeLabel] = v
	}
	meta["labels"] = own
	return map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": meta,
		"spec": map[string]any{"replicas": 1, "revisionHistoryLimit": 1, "strategy": map[string]any{"type": "Recreate"},
			"selector": map[string]any{"matchLabels": mine},
			"template": map[string]any{"metadata": map[string]any{"labels": labels},
				"spec": map[string]any{"automountServiceAccountToken": false, "enableServiceLinks": false, "terminationGracePeriodSeconds": 5, "securityContext": security,
					"containers": []any{map[string]any{"name": "relay", "image": r.image, "args": args, "ports": ports,
						"securityContext": map[string]any{"allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true, "capabilities": map[string]any{"drop": []string{"ALL"}}},
						"readinessProbe":  map[string]any{"exec": map[string]any{"command": []string{"ploceus", "relay", "ready", strconv.Itoa(r.control)}}, "periodSeconds": 2, "timeoutSeconds": 2, "failureThreshold": 1},
						"resources":       map[string]any{"requests": map[string]string{"cpu": "10m", "memory": "32Mi"}, "limits": map[string]string{"cpu": "500m", "memory": "128Mi"}}}}}}}}
}

// look reads the workloads before the pods: a pod that starts in between is still seen.
func (r *replacement) look() (w, d *kube.Workload, podsW, podsD int, err error) {
	all, err := r.Workloads()
	if err != nil {
		return nil, nil, 0, 0, err
	}
	w, d = pick(all, r.Name)
	left := func(selector string) (count int) {
		var l struct{ Items []kube.Pod }
		if err == nil {
			err = r.Get(&l, "pods", "-l", selector)
		}
		for _, p := range l.Items {
			if p.Status.Phase != "Succeeded" && p.Status.Phase != "Failed" { // nothing runs in those any more
				count++
			}
		}
		return count
	}
	podsW, podsD = left(r.selector()), left(kube.DevLabel+"="+r.Name)
	return w, d, podsW, podsD, err
}

func (r *replacement) do(m lease.Move, w, d *kube.Workload) error {
	create := func(verb, version string) error {
		raw, err := json.Marshal(r.standIn(*w, version))
		if err != nil {
			return err
		}
		_, err = r.Cluster.Run(raw, verb, "-f", "-")
		if err != nil && (strings.Contains(err.Error(), "already exists") || strings.Contains(err.Error(), "Conflict") || strings.Contains(err.Error(), "NotFound")) {
			return kube.ErrChanged
		}
		return err
	}
	switch m {
	case lease.CreateDev:
		return create("create", "")
	case lease.ClaimDev:
		return create("replace", d.Metadata.ResourceVersion)
	case lease.StopOriginal:
		return lease.Apply(r.Cluster, lease.TakeOver(*w, r.Session))
	case lease.ClearDev:
		return lease.Apply(r.Cluster, lease.LetGo(*d))
	case lease.DeleteDev:
		_, err := r.Cluster.Run(nil, "delete", "deployment", lease.DevName(r.Name), "--ignore-not-found", "--wait=false")
		return err
	case lease.RestoreOriginal:
		return lease.Apply(r.Cluster, lease.GiveBack(*w, r.Cluster.TimeOrLocal()))
	}
	return nil
}

// advance goes on until the session is where it has to be: holds, or finished when it ends.
func (r *replacement) advance(ctx context.Context, until lease.Move) error {
	failures, steady, said := 0, 0, false
	for {
		sent := time.Now()
		w, d, podsW, podsD, err := r.look()
		if ctx.Err() != nil {
			return errors.Join(ctx.Err(), err)
		}
		m := lease.WaitForPods
		if err == nil {
			if m, err = r.Next(w, d, podsW, podsD); err != nil {
				return err
			}
			if r.Made && !r.Ending && sent.Sub(r.lastRenewal().received) >= lease.BeatEvery {
				err = r.renew(false)
			}
		}
		if err == nil && m == until {
			if steady++; m == lease.Finished || steady >= 3 { // a pod can still have been on its way
				return nil
			}
		} else {
			steady = 0
		}
		if err == nil {
			if m == lease.WaitForPods && !r.Ending && !said {
				said = true
				fmt.Fprintf(r.out, "waiting until %s has stopped in the cluster\n", r.Name)
			}
			err = r.do(m, w, d)
		}
		pause := 500 * time.Millisecond
		switch {
		case err == nil || errors.Is(err, kube.ErrChanged):
			failures = 0
		case errors.Is(err, lease.ErrLost):
			return err
		default:
			if failures++; failures >= 5 && !r.Ending {
				return err
			}
			pause = 2 * time.Second
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(pause):
		}
	}
}

func (r *replacement) lastRenewal() renewal {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.renewed
}

// renew raises the heartbeat, but only while the session is still ours; taken says the original has to be ours as well.
func (r *replacement) renew(taken bool) error {
	for try := 0; ; try++ {
		sent := time.Now()
		all, err := r.Workloads()
		if err != nil {
			return err
		}
		w, d := pick(all, r.Name)
		if err := r.Check(w, d, taken); err != nil {
			return err
		}
		n, _ := strconv.Atoi(d.Metadata.Annotations[lease.HeartbeatKey])
		err = r.Annotate(*d, map[string]any{lease.HeartbeatKey: strconv.Itoa(n + 1)}, nil)
		if errors.Is(err, kube.ErrChanged) && try < 5 {
			continue
		}
		if err != nil {
			return err
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.renewed = renewal{sent.UnixMilli(), sent}
		if r.command != nil {
			r.command.renew(sent)
		}
		return nil
	}
}

// keep renews until ctx ends, or returns why the session is lost.
func (r *replacement) keep(ctx context.Context) error {
	said := false
	for {
		pause := lease.BeatEvery - time.Since(r.lastRenewal().received)
		if pause <= 0 {
			pause = 2 * time.Second // the last try failed
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(pause):
		}
		if err := r.renew(true); errors.Is(err, lease.ErrLost) {
			return err
		} else if err != nil && !said {
			then := "the command stops"
			if r.byHand {
				then = "the connection closes"
			}
			fmt.Fprintf(r.out, "ploceus: can't reach the cluster, %s after %s without contact: %v\n", then, lease.StopAfter, err)
			said = true
		} else if err == nil {
			said = false
		}
	}
}

// run replaces the workload for as long as then takes. In every case the program has ended, or lost its connection, before
// the original may return; what can't be done here any more, the waker does when the lease ends.
func (r *replacement) run(ctx context.Context, then func(context.Context, <-chan error) error) (err error) {
	if !signal.Ignored(syscall.SIGHUP) { // a closed terminal ends it too
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, syscall.SIGHUP)
		defer stop()
	}
	asked := ctx
	defer func() {
		if e := r.end(); e != nil {
			fmt.Fprintf(r.out, "%s isn't given back yet (%v); the cluster does that by itself after about a minute\n", r.Name, e)
		}
		if asked.Err() != nil {
			err = nil
		}
	}()
	starting, cancel := context.WithTimeout(ctx, stopTimeout)
	err = r.advance(starting, lease.Holds)
	cancel()
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("%s doesn't stop in the cluster within %s", r.Name, stopTimeout)
		}
		return err
	}
	if err := r.renew(true); err != nil {
		return err
	}
	keeping, stopKeeping := context.WithCancel(context.Background())
	lost := make(chan error, 1)
	var busy sync.WaitGroup
	busy.Go(func() { lost <- r.keep(keeping) })
	defer busy.Wait()
	defer stopKeeping()

	tunnel, disconnect := context.WithCancel(context.Background())
	l := &relay.Laptop{Ports: r.local, Silence: relay.Silence}
	connected := make(chan struct{})
	busy.Go(func() { r.tunnel(tunnel, l, connected) })
	defer disconnect()
	quiet := r.Narrate(r.out)
	select {
	case <-connected:
	case <-ctx.Done():
		err = ctx.Err()
	case err = <-lost:
	case <-time.After(linkTimeout):
		err = fmt.Errorf("no connection with the stand-in of %s after %s", r.Name, linkTimeout)
	}
	quiet()
	if err != nil {
		return err
	}
	fmt.Fprintf(r.out, "\n%s is replaced: its traffic comes to this machine.", r.Name)
	for _, p := range r.listen {
		fmt.Fprintf(r.out, " %d -> localhost:%d", p.ContainerPort, r.local[p.ContainerPort])
	}
	fmt.Fprintln(r.out)
	return then(ctx, lost)
}

// runCommand starts the command under a guard and returns when nothing of it is left.
func (r *replacement) runCommand(ctx context.Context, lost <-chan error, command, environ []string) error {
	r.mu.Lock()
	g, err := startGuarded(command, environ, r.renewed.received)
	r.command = g
	r.mu.Unlock()
	if err != nil {
		return err
	}
	ended := make(chan error, 1)
	go func() { ended <- g.wait() }()
	select {
	case err = <-ended:
	case <-ctx.Done():
		g.stop()
		err = <-ended
	case why := <-lost:
		fmt.Fprintln(r.out, "\nstopping the command:", why)
		g.stop()
		<-ended //nolint:errcheck // why says more
		return why
	}
	if why := r.awaitPorts(lost); why != nil {
		return why
	}
	if stop, _ := lease.Overdue(r.lastRenewal().age(time.Now())); stop {
		return fmt.Errorf("the command was stopped: no contact with the cluster for %s, so %s returns there", lease.StopAfter, r.Name)
	}
	return err
}

// awaitPorts returns when nothing listens in the place of the original any more. A build daemon or container engine can
// have started the program outside the process group of the command; the session goes on until it is gone.
func (r *replacement) awaitPorts(lost <-chan error) error {
	said := false
	for {
		busy := slices.DeleteFunc(slices.Sorted(maps.Values(r.local)), isFree)
		if len(busy) == 0 {
			return nil
		}
		if !said {
			said = true
			fmt.Fprintf(r.out, "\nthe command ended, but something still listens on localhost:%d; end that program, %s stays out of the cluster until then\n", busy[0], r.Name)
		}
		select {
		case why := <-lost:
			fmt.Fprintf(r.out, "\nWARNING: %s can return to the cluster while localhost:%d is still in use: %v\n", r.Name, busy[0], why)
			return why
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// attend holds the session for a program that somebody else starts. A closed port doesn't end it, as a debugger restarts
// the program; only being asked to stop or a lost lease does. cut closes the connection to the environment.
func (r *replacement) attend(ctx context.Context, lost <-chan error, cut func()) error {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	abandon := func(why error) error {
		cut()
		// said here too: after Ctrl-C the error isn't shown
		fmt.Fprintf(r.out, "\nploceus closed its connection to %s; stop the program in your IDE: %v\n", r.NS, why)
		return why
	}
	said := false
	for {
		select {
		case why := <-lost:
			return abandon(why)
		case <-tick.C:
		}
		if stop, _ := lease.Overdue(r.lastRenewal().age(time.Now())); stop {
			return abandon(fmt.Errorf("no contact with the cluster for %s, so %s returns there", lease.StopAfter, r.Name))
		}
		if ctx.Err() == nil {
			continue // isFree takes the port for a moment, which could get in the way of a starting program
		}
		busy := slices.DeleteFunc(slices.Sorted(maps.Values(r.local)), isFree)
		if len(busy) == 0 {
			cut()
			return nil
		}
		if !said {
			said = true
			fmt.Fprintf(r.out, "\nsomething still listens on localhost:%d; stop the program in your IDE, %s stays out of the cluster until then\n", busy[0], r.Name)
		}
	}
}

func (r *replacement) end() error {
	r.Ending = true
	ctx, cancel := context.WithTimeout(context.Background(), returnTimeout)
	defer cancel()
	if err := r.advance(ctx, lease.Finished); err != nil {
		return err
	}
	if r.Made {
		fmt.Fprintf(r.out, "%s goes back to the cluster\n", r.Name)
	}
	return nil
}

// tunnel keeps a port-forward to the relay alive, on whichever pod runs. That pod isn't ready before the laptop is there.
func (r *replacement) tunnel(ctx context.Context, l *relay.Laptop, connected chan struct{}) {
	var mu sync.Mutex
	address := ""
	l.Dial = func() (net.Conn, error) {
		mu.Lock()
		defer mu.Unlock()
		if address == "" {
			return nil, errors.New("no port-forward")
		}
		return net.DialTimeout("tcp4", address, time.Second)
	}
	var links sync.WaitGroup
	links.Go(func() { l.Run(ctx) })
	defer links.Wait()
	first := true
	for ctx.Err() == nil {
		at, stop, ended := r.forward(ctx)
		began := time.Now()
		mu.Lock()
		address = at
		mu.Unlock()
		for up := false; at != "" && ctx.Err() == nil; {
			heard := l.LastHeard()
			if !up && heard.After(began) {
				up = true
				if first {
					close(connected)
					first = false
				} else {
					fmt.Fprintf(r.out, "ploceus: connected to the cluster again\n")
				}
			}
			if time.Since(began) > 2*l.Silence && time.Since(heard) > l.Silence {
				break
			}
			select {
			case <-ended:
				at = ""
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
		}
		mu.Lock()
		address = ""
		mu.Unlock()
		stop()
		if ctx.Err() == nil {
			select {
			case <-ctx.Done():
			case <-time.After(500 * time.Millisecond):
			}
		}
	}
}

// forward starts one port-forward and returns the address it listens on, or nothing when no relay runs.
func (r *replacement) forward(ctx context.Context) (address string, stop func(), ended chan struct{}) {
	ended = make(chan struct{})
	var l struct{ Items []kube.Pod }
	if err := r.Get(&l, "pods", "-l", kube.DevLabel+"="+r.Name); err != nil {
		return "", func() {}, ended
	}
	var p kube.Pod
	for _, o := range l.Items {
		if o.Status.Phase == "Running" && o.Metadata.DeletionTimestamp == nil && o.Metadata.CreationTimestamp >= p.Metadata.CreationTimestamp {
			p = o
		}
	}
	if p.Metadata.Name == "" {
		return "", func() {}, ended
	}
	child, cancel := context.WithCancel(ctx)
	plain := r.Cluster
	plain.Steady = false // it has to last
	c := plain.Command("port-forward", "--address", "127.0.0.1", "pod/"+p.Metadata.Name, ":"+strconv.Itoa(r.control))
	cmd := exec.CommandContext(child, c.Path, c.Args[1:]...)
	cmd.Env, cmd.SysProcAttr = c.Env, &syscall.SysProcAttr{Setpgid: true}
	var wait func() error
	stdout, err := cmd.StdoutPipe()
	if err == nil {
		wait, err = startReaped(cmd)
	}
	if err != nil {
		cancel()
		return "", func() {}, ended
	}
	found := make(chan string, 1)
	go func() {
		defer close(ended)
		lines := bufio.NewScanner(stdout) // it reports every connection, so go on reading
		for lines.Scan() {
			if f := strings.Fields(lines.Text()); len(f) > 2 && f[0] == "Forwarding" {
				select {
				case found <- f[2]:
				default:
				}
			}
		}
		_ = wait()
	}()
	select {
	case address = <-found:
	case <-ended:
	case <-child.Done():
	case <-time.After(15 * time.Second):
	}
	return address, func() { cancel(); <-ended }, ended
}
