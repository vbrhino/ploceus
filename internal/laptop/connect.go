package laptop

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/wake"
)

// Connect makes every service of an environment reachable on localhost, so a service can run on the developer's own
// machine against the rest. A service keeps its own port when that is free. 8080 is left for the service that runs
// here. A port once given to a service stays the same, so it can be used in an IDE.

const (
	localPort  = 8080
	firstSpare = 18100
	// The pages of "ploceus ui" and "ui --cluster": a service of an environment there could read the session from the
	// browser.
	uiPort, clusterUIPort = 18090, 18091
)

var pollEvery = 2 * time.Second

//go:embed names/names.jar
var namesJar []byte

type Connection struct {
	PID   int            `json:"pid"`
	Ports map[string]int `json:"ports"` // "redis:6379" -> port on localhost
}

func connectFile(ns string) string { return filepath.Join(config.Home(), "connect", ns+".json") }

func ReadConnection(ns string) (c Connection) {
	if raw, err := os.ReadFile(connectFile(ns)); err == nil {
		_ = json.Unmarshal(raw, &c)
	}
	if c.Ports == nil {
		c.Ports = map[string]int{}
	}
	return c
}

func (c Connection) Alive() bool { return c.PID > 0 && syscall.Kill(c.PID, 0) == nil }

func (c Connection) write(ns string) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(connectFile(ns)), 0o700); err != nil {
		return err
	}
	return os.WriteFile(connectFile(ns), raw, 0o600)
}

type servicePort struct {
	Name       string
	Port       int
	Protocol   string
	TargetPort any
}

type service struct {
	Metadata struct {
		Name   string
		Labels map[string]string
	}
	Spec struct {
		Type, ExternalName string
		Selector           map[string]string
		Ports              []servicePort
	}
}

type endpointPod struct {
	Metadata struct {
		Name              string
		Labels            map[string]string
		DeletionTimestamp *string
	}
	Spec struct {
		Containers []struct {
			Ports []struct {
				Name          string
				ContainerPort int
			}
		}
	}
	Status struct {
		Conditions []struct{ Type, Status string }
	}
}

func (p endpointPod) ready() bool {
	for _, c := range p.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True" && p.Metadata.DeletionTimestamp == nil
		}
	}
	return false
}

// target finds the port inside the pod that belongs to a port of the service.
func (p endpointPod) target(s servicePort) int {
	switch t := s.TargetPort.(type) {
	case float64:
		return int(t)
	case string:
		for _, c := range p.Spec.Containers {
			for _, port := range c.Ports {
				if port.Name == t {
					return port.ContainerPort
				}
			}
		}
		return 0
	}
	return s.Port
}

type endpoint struct {
	name string
	kube.Cluster
	service
}

// endpoints lists the services of an environment; what runs centrally is looked up there.
func endpoints(k kube.Cluster) ([]endpoint, error) {
	var own struct{ Items []service }
	if err := k.Get(&own, "services"); err != nil {
		return nil, err
	}
	var shared struct{ Items []service }
	if slices.ContainsFunc(own.Items, func(s service) bool { return s.Metadata.Labels[kube.AliasLabel] == "true" }) {
		if err := k.In(kube.SharedNS).Get(&shared, "services"); err != nil {
			return nil, err
		}
	}
	var found []endpoint
	for _, s := range own.Items {
		at := k
		if s.Metadata.Labels[kube.AliasLabel] == "true" {
			i := slices.IndexFunc(shared.Items, func(c service) bool { return c.Metadata.Name == s.Metadata.Name })
			if i < 0 {
				continue
			}
			s, at = shared.Items[i], k.In(kube.SharedNS)
		}
		s.Spec.Ports = slices.DeleteFunc(slices.Clone(s.Spec.Ports), func(p servicePort) bool { return p.Protocol != "" && p.Protocol != "TCP" })
		if len(s.Spec.Selector) > 0 && len(s.Spec.Ports) > 0 {
			found = append(found, endpoint{s.Metadata.Name, at, s})
		}
	}
	slices.SortFunc(found, func(a, b endpoint) int { return strings.Compare(a.name, b.name) })
	// "db" and "db-headless" usually lead to the same pods and port; one address is enough.
	seen := map[string]bool{}
	return slices.DeleteFunc(found, func(e endpoint) bool {
		if !strings.HasSuffix(e.name, "-headless") {
			seen[e.name] = true
			return false
		}
		return seen[strings.TrimSuffix(e.name, "-headless")]
	}), nil
}

func portKey(service string, port int) string { return service + ":" + strconv.Itoa(port) }

func isFree(port int) bool {
	for _, host := range []string{"127.0.0.1", "0.0.0.0"} { // another program may listen on either
		l, err := net.Listen("tcp4", net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			return false
		}
		l.Close()
	}
	return true
}

// pagePorts are those of the address of the page of the server, that of the settings and a kept one on this machine: a
// service of an environment there could read the session from the browser.
func pagePorts() map[int]bool {
	ports := map[int]bool{}
	add := func(port string) {
		if n, err := strconv.Atoi(port); err == nil {
			ports[n] = true
		}
	}
	add(cmp.Or(strings.TrimPrefix(config.HTTPPort, ":"), "80"))
	kept, err := readKept(config.Home())
	if err != nil || kept.Server == "" {
		return ports
	}
	if u, err := url.Parse(kept.Server); err == nil && (localName(u.Hostname()) || net.ParseIP(u.Hostname()).IsLoopback()) {
		fallback := map[string]string{"http": "80", "https": "443"}[u.Scheme]
		add(cmp.Or(u.Port(), fallback))
	}
	return ports
}

// assign gives every service port a port on localhost, keeping earlier choices that are still possible.
func assign(all []endpoint, before map[string]int, free func(int) bool) map[string]int {
	ports, taken := map[string]int{}, map[int]bool{localPort: true, uiPort: true, clusterUIPort: true}
	claim := func(key string, port int) bool {
		if port < 1024 || taken[port] || !free(port) {
			return false
		}
		ports[key], taken[port] = port, true
		return true
	}
	var rest []string
	own := map[string]int{}
	for _, e := range all {
		for _, p := range e.Spec.Ports {
			key := portKey(e.name, p.Port)
			own[key] = p.Port
			if before[key] == 0 || !claim(key, before[key]) {
				rest = append(rest, key)
			}
		}
	}
	for _, key := range rest {
		if claim(key, own[key]) {
			continue
		}
		for port := firstSpare; port < 65535 && !claim(key, port); port++ {
		}
	}
	return ports
}

// forwarder keeps one kubectl port-forward per service alive, on a pod that is ready.
type forwarder struct {
	kube.Cluster
	ports map[string]int
	here  map[string]int // like ports, for services that a command on this machine answers itself
	log   io.Writer
	on    map[string]*tunnel
	page  map[int]bool // never a port of a service
}

type tunnel struct {
	pod  string
	args []string
	stop context.CancelFunc
	done chan struct{}
}

func (f *forwarder) sync(ctx context.Context, all []endpoint) error {
	pods := map[string][]endpointPod{}
	for _, e := range all {
		if _, ok := pods[e.NS]; !ok {
			var l struct{ Items []endpointPod }
			if err := e.Get(&l, "pods"); err != nil {
				return err
			}
			pods[e.NS] = l.Items
		}
	}
	for _, e := range all {
		var ready []endpointPod
		for _, p := range pods[e.NS] {
			matches := p.ready()
			for key, value := range e.Spec.Selector {
				matches = matches && p.Metadata.Labels[key] == value
			}
			if matches {
				ready = append(ready, p)
			}
		}
		now := f.on[e.name]
		if now != nil { // it stays on its pod while that one is ready
			if i := slices.IndexFunc(ready, func(p endpointPod) bool { return p.Metadata.Name == now.pod }); i > 0 {
				ready[0] = ready[i]
			}
		}
		var p endpointPod
		var args []string
		if len(ready) > 0 {
			p = ready[0]
			args = []string{"port-forward", "--address", "127.0.0.1", "pod/" + p.Metadata.Name}
			for _, s := range e.Spec.Ports {
				if local, inside := f.ports[portKey(e.name, s.Port)], p.target(s); local > 0 && inside > 0 {
					args = append(args, fmt.Sprintf("%d:%d", local, inside))
				}
			}
		}
		if now != nil {
			ended := false
			select {
			case <-now.done:
				ended = true
			default:
			}
			if !ended && slices.Equal(now.args, args) { // another pod, or other ports, and it is made anew
				continue
			}
			now.stop()
			<-now.done
			delete(f.on, e.name)
		}
		if len(args) <= 4 {
			continue
		}
		child, stop := context.WithCancel(ctx)
		cmd := e.Command(args...)
		run := exec.CommandContext(child, cmd.Path, cmd.Args[1:]...)
		run.Env = cmd.Env
		run.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // Ctrl-C reaches us first
		t := &tunnel{pod: p.Metadata.Name, args: args, stop: stop, done: make(chan struct{})}
		wait, err := startReaped(run)
		if err != nil {
			stop()
			return err
		}
		go func() { _ = wait(); close(t.done) }()
		f.on[e.name] = t
	}
	return nil
}

// refresh follows the environment: services that were deployed or removed since, and pods that were replaced.
func (f *forwarder) refresh(ctx context.Context, all *[]endpoint, c *Connection) error {
	latest, err := endpoints(f.Cluster)
	if err != nil {
		return err
	}
	latest = elsewhere(latest, f.here)
	names := func(l []endpoint) (keys []string) {
		for _, e := range l {
			for _, p := range e.Spec.Ports {
				keys = append(keys, portKey(e.name, p.Port))
			}
		}
		return keys
	}
	if before, after := names(*all), names(latest); !slices.Equal(before, after) {
		for name, t := range f.on {
			if !slices.ContainsFunc(latest, func(e endpoint) bool { return e.name == name }) {
				t.stop()
				<-t.done
				delete(f.on, name)
			}
		}
		mine := map[int]bool{} // busy, but by us
		for _, port := range f.ports {
			mine[port] = true
		}
		f.ports = assign(latest, f.ports, func(p int) bool { return !f.page[p] && !uses(f.here, p) && (mine[p] || isFree(p)) })
		if err := (Connection{PID: c.PID, Ports: f.ports}).write(f.NS); err != nil {
			return err
		}
		for _, key := range after {
			if !slices.Contains(before, key) {
				fmt.Fprintf(f.log, "new: %s on localhost:%d\n", key, f.ports[key])
			}
		}
	}
	*all = latest
	return f.sync(ctx, latest)
}

// elsewhere leaves out the services that a command on this machine answers.
func elsewhere(all []endpoint, here map[string]int) []endpoint {
	return slices.DeleteFunc(all, func(e endpoint) bool {
		return slices.ContainsFunc(e.Spec.Ports, func(p servicePort) bool { return here[portKey(e.name, p.Port)] > 0 })
	})
}

func uses(ports map[string]int, port int) bool {
	return slices.Contains(slices.Collect(maps.Values(ports)), port)
}

func (f *forwarder) close() {
	for _, t := range f.on {
		t.stop()
		<-t.done
	}
}

// Open starts forwarding and returns once every service that runs answers on localhost. What is in here stays out.
func Open(k kube.Cluster, ctx context.Context, out io.Writer, here map[string]int) (Connection, func(), error) {
	if c := ReadConnection(k.NS); c.Alive() {
		return c, func() {}, nil // somebody on this machine already keeps it open
	}
	if err := use(k); err != nil {
		return Connection{}, nil, err
	}
	all, err := endpoints(k)
	if err != nil {
		return Connection{}, nil, err
	}
	all = elsewhere(all, here)
	page := pagePorts()
	free := func(p int) bool { return !page[p] && !uses(here, p) && isFree(p) }
	c := Connection{PID: os.Getpid(), Ports: assign(all, ReadConnection(k.NS).Ports, free)}
	// Closing has to take the connection away at once, so cancel ends every port-forward and every call that runs.
	ctx, cancel := context.WithCancel(ctx)
	following := k
	following.Context = ctx
	f := &forwarder{Cluster: following, ports: c.Ports, here: here, log: out, on: map[string]*tunnel{}, page: page}
	for i := range all {
		all[i].Context = ctx
	}
	if err := f.sync(ctx, all); err != nil {
		cancel()
		f.close()
		return c, nil, err
	}
	if err := c.write(k.NS); err != nil {
		cancel()
		f.close()
		return c, nil, err
	}
	for _, e := range all {
		for _, p := range e.Spec.Ports {
			for try := 0; f.on[e.name] != nil && try < 50 && isFree(c.Ports[portKey(e.name, p.Port)]); try++ {
				time.Sleep(100 * time.Millisecond)
			}
		}
	}
	var busy sync.WaitGroup
	busy.Add(1)
	go func() {
		defer busy.Done()
		touched, said := time.Now(), ""
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(pollEvery):
			}
			err := f.refresh(ctx, &all, &c)
			switch {
			case err == nil:
				said = ""
			case ctx.Err() == nil && err.Error() != said: // once, not at every try: a session that ended stays so
				said = err.Error()
				fmt.Fprintln(out, "connection:", said)
			}
			if time.Since(touched) > 10*time.Minute { // working against an environment is using it
				var gone kube.Deleting
				if err := following.Touch(); errors.As(err, &gone) {
					fmt.Fprintln(out, "connection:", err)
				}
				touched = time.Now()
			}
		}
	}()
	return c, func() {
		cancel()
		busy.Wait()
		f.close()
		_ = Connection{Ports: f.ports}.write(k.NS)
	}, nil
}

// use records that somebody is here. A closed environment takes no record of that, and can still be reached.
func use(k kube.Cluster) error {
	if err := k.Touch(); !kube.RefusedAsClosed(err) {
		return err
	}
	return nil
}

func wakeAll(k kube.Cluster, out io.Writer) error {
	if err := use(k); err != nil { // before anything is started there
		return err
	}
	n, err := wake.Request(k, "")
	if err != nil || n == 0 {
		return err
	}
	fmt.Fprintf(out, "waking %s first\n", k.NS)
	return wake.Await(k, out, wake.Everything)
}

func interruptible() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func Connect(out io.Writer, ns string) error {
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	// Also when the terminal closes: the file would go on saying that this process connects.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if c := ReadConnection(ns); c.Alive() {
		printPorts(out, c)
		return fmt.Errorf("%s is already connected by process %d", ns, c.PID)
	}
	// Not waited for: what wakes is forwarded once its pod is ready, and a wait would hold up the end of this process too.
	if n, err := wake.Request(k, ""); err != nil {
		return err
	} else if n > 0 {
		fmt.Fprintf(out, "waking %s: a service answers once it runs\n", ns)
	}
	c, closeAll, err := Open(k, ctx, out, nil)
	if err != nil {
		return err
	}
	defer closeAll()
	printPorts(out, c)
	fmt.Fprintf(out, "\n%s is on localhost. Ctrl-C ends the connection.\n", ns)
	<-ctx.Done()
	return nil
}

func printPorts(out io.Writer, c Connection) {
	for _, key := range slices.Sorted(maps.Keys(c.Ports)) {
		name, port, _ := strings.Cut(key, ":")
		note := ""
		if port != strconv.Itoa(c.Ports[key]) {
			note = "   (" + port + " inside)"
		}
		fmt.Fprintf(out, "%-32s localhost:%d%s\n", name, c.Ports[key], note)
	}
}

// javaOptions make Java find services by their own name, for addresses that are built into a program. A service that got
// another port is left out: its name would lead to the wrong program.
func javaOptions(file string, ports map[string]int) (options string, moved []string) {
	same := map[string]bool{}
	for key, local := range ports {
		name, port, _ := strings.Cut(key, ":")
		if _, known := same[name]; !known {
			same[name] = true
		}
		same[name] = same[name] && port == strconv.Itoa(local)
	}
	var names []string
	for _, name := range slices.Sorted(maps.Keys(same)) {
		if same[name] {
			names = append(names, name)
		} else {
			moved = append(moved, name)
		}
	}
	return fmt.Sprintf(`"-javaagent:%s" -Dploceus.names=%s`, file, strings.Join(names, ",")), moved
}

// localize replaces addresses of services by the address they have on this machine.
func localize(value, ns string, ports map[string]int) string {
	for _, key := range slices.Backward(slices.SortedFunc(maps.Keys(ports), func(a, b string) int { return len(a) - len(b) })) {
		name, port, _ := strings.Cut(key, ":")
		host := `(^|[^A-Za-z0-9.-])` + regexp.QuoteMeta(name) + `(?:\.` + regexp.QuoteMeta(ns) + `(?:\.svc(?:\.cluster\.local)?)?)?`
		to := "${1}localhost:" + strconv.Itoa(ports[key])
		value = regexp.MustCompile(host+`:`+port+`\b`).ReplaceAllString(value, to)
		if port == "80" {
			value = regexp.MustCompile(`(http://)`+regexp.QuoteMeta(name)+`($|/)`).ReplaceAllString(value, to+"${2}")
		}
	}
	return value
}

type containerEnv struct {
	EnvFrom []struct {
		Prefix                  string
		ConfigMapRef, SecretRef *struct {
			Name     string
			Optional bool
		}
	}
	Env []struct {
		Name, Value string
		ValueFrom   *struct {
			ConfigMapKeyRef, SecretKeyRef *struct {
				Name, Key string
				Optional  bool
			}
		}
	}
}

// containerOf finds the first container of a workload, whose variables a command gets.
func containerOf(k kube.Cluster, workload string) (*containerEnv, error) {
	var l struct {
		Items []struct {
			Metadata struct {
				Name   string
				Labels map[string]string
			}
			Spec struct {
				Template struct {
					Spec struct{ Containers []containerEnv }
				}
			}
		}
	}
	if err := k.Get(&l, "deployments,statefulsets"); err != nil {
		return nil, err
	}
	var names []string
	var c *containerEnv
	for _, w := range l.Items {
		if w.Metadata.Labels[kube.DevLabel] != "" {
			continue
		}
		names = append(names, w.Metadata.Name)
		if w.Metadata.Name == workload && len(w.Spec.Template.Spec.Containers) > 0 {
			c = &w.Spec.Template.Spec.Containers[0]
		}
	}
	if c == nil {
		return nil, fmt.Errorf("%q does not run in %s; choose one of %s", workload, k.NS, strings.Join(names, ", "))
	}
	return c, nil
}

// addEnvFrom adds the variables of the ConfigMaps and Secrets that a container takes as a whole.
func addEnvFrom(vars map[string]string, c *containerEnv, source func(kind, name string, optional bool) (map[string]string, error)) error {
	for _, from := range c.EnvFrom {
		kind, ref := "configmap", from.ConfigMapRef
		if from.SecretRef != nil {
			kind, ref = "secret", from.SecretRef
		}
		if ref == nil {
			continue
		}
		data, err := source(kind, ref.Name, ref.Optional)
		if err != nil {
			return err
		}
		for key, v := range data {
			vars[from.Prefix+key] = v
		}
	}
	return nil
}

// environmentOf reads the variables a workload gets in the cluster. What only exists inside a pod is reported, not
// guessed. Those that belong to this machine are left out, and named.
func environmentOf(out io.Writer, k kube.Cluster, workload string) (vars map[string]string, skipped []string, err error) {
	c, err := containerOf(k, workload)
	if err != nil {
		return nil, nil, err
	}
	cache := map[string]map[string]string{}
	source := func(kind, name string, optional bool) (map[string]string, error) {
		if data, ok := cache[kind+name]; ok {
			return data, nil
		}
		var o struct{ Data map[string]string }
		if err := k.Get(&o, kind, name); err != nil {
			if optional && strings.Contains(err.Error(), "NotFound") {
				return nil, nil
			}
			return nil, err
		}
		if kind == "secret" {
			for key, v := range o.Data {
				raw, err := base64.StdEncoding.DecodeString(v)
				if err != nil {
					return nil, err
				}
				o.Data[key] = string(raw)
			}
		}
		cache[kind+name] = o.Data
		return o.Data, nil
	}
	vars = map[string]string{}
	if err := addEnvFrom(vars, c, source); err != nil {
		return nil, nil, err
	}
	reference := regexp.MustCompile(`\$\(([^)]+)\)`)
	for _, e := range c.Env {
		value := e.Value
		if e.ValueFrom != nil {
			kind, ref := "configmap", e.ValueFrom.ConfigMapKeyRef
			if e.ValueFrom.SecretKeyRef != nil {
				kind, ref = "secret", e.ValueFrom.SecretKeyRef
			}
			if ref == nil {
				skipped = append(skipped, e.Name)
				continue
			}
			data, err := source(kind, ref.Name, ref.Optional)
			if err != nil {
				return nil, nil, err
			}
			found, ok := data[ref.Key]
			if !ok {
				continue
			}
			value = found
		}
		vars[e.Name] = reference.ReplaceAllStringFunc(value, func(m string) string {
			if v, ok := vars[m[2:len(m)-1]]; ok {
				return v
			}
			return m
		})
	}
	// Once, so that the command, the file and the replacement all get the same.
	var left []string
	for name := range vars {
		if ofTheMachine(name) {
			delete(vars, name)
			left = append(left, name)
		}
	}
	if len(left) > 0 {
		slices.Sort(left)
		fmt.Fprintf(out, "left out, as they belong to this machine: %s\n", strings.Join(left, ", ")) // names, never their values
	}
	return vars, skipped, nil
}

// Run starts a command on this machine with the variables of a workload, against the rest of the environment.
// With replace the command also takes the workload's place; ports says where it listens when that isn't the same port.
// Without a command, replace writes the variables to envFile and waits while somebody else runs the program.
func Run(out io.Writer, ns, workload, envFile string, command []string, replace bool, ports map[int]int) error {
	if workload == "" || len(command) == 0 && envFile == "" || len(ports) > 0 && !replace {
		if replace || len(ports) > 0 {
			return errors.New("use: ploceus run <workload> --replace [--port 8080:9090] -n <ns> (-- <command> | --env-file <file>)")
		}
		return errors.New("use: ploceus run <workload> -n <ns> -- <command>, or --env-file <file> for an IDE")
	}
	k, err := kube.Developer(ns)
	if err != nil {
		return err
	}
	ctx, stop := interruptible()
	defer stop()
	var r *replacement
	here := map[string]int{}
	if replace {
		if r, err = prepareReplace(k, out, workload, command, ports); err != nil {
			return err
		}
		if r.byHand { // the file is written after the takeover, too late to find out
			if err := canWrite(envFile); err != nil {
				return err
			}
		}
		here = r.here
	}
	if err := wakeAll(k, out); err != nil {
		return err
	}
	vars, skipped, err := environmentOf(out, k, workload)
	if err != nil {
		return err
	}
	if r != nil && r.byHand {
		return r.fromIDE(ctx, k, envFile, vars, skipped)
	}
	_, closeAll, err := reach(ctx, k, out, here, vars, skipped, len(command) > 0)
	if err != nil {
		return err
	}
	defer closeAll()
	if envFile != "" {
		if err := writeEnvFile(out, envFile, vars); err != nil {
			return err
		}
	}
	if len(command) == 0 {
		fmt.Fprintln(out, "Ctrl-C ends the connection.")
		<-ctx.Done()
		return nil
	}
	return runWith(ctx, r, command, vars)
}

// reach connects to the environment, points the variables at this machine and tells what it did. The connection stays
// when ctx ends, as a program still needs it while it stops.
func reach(ctx context.Context, k kube.Cluster, out io.Writer, here map[string]int, vars map[string]string, skipped []string, forCommand bool) (Connection, func(), error) {
	c, closeAll, err := Open(k, context.WithoutCancel(ctx), out, here)
	if err != nil {
		return c, nil, err
	}
	all := c
	all.Ports = maps.Clone(c.Ports)
	maps.Copy(all.Ports, here)
	set, moved, err := localVariables(vars, k.NS, all.Ports, forCommand)
	if err != nil {
		closeAll()
		return c, nil, err
	}
	printPorts(out, all)
	if len(moved) > 0 {
		fmt.Fprintf(out, "\non another port; an address that is written in the code itself doesn't reach them: %s\n", strings.Join(moved, ", "))
	}
	fmt.Fprintf(out, "\nset to localhost: %s\n", strings.Join(set, ", "))
	if len(skipped) > 0 {
		fmt.Fprintf(out, "only known inside a pod, so not set: %s\n", strings.Join(skipped, ", "))
	}
	return c, closeAll, nil
}

// fromIDE replaces the workload for a program that the developer starts. It connects and writes the file only after the
// original has stopped, so a program that is started early can't work beside it.
func (r *replacement) fromIDE(ctx context.Context, k kube.Cluster, envFile string, vars map[string]string, skipped []string) error {
	signal.Ignore(syscall.SIGTSTP) // suspended, ploceus couldn't close the connection
	defer signal.Reset(syscall.SIGTSTP)
	return r.run(ctx, func(ctx context.Context, lost <-chan error) error {
		cut := func() {}
		c, closeAll, err := reach(ctx, k, r.out, r.here, vars, skipped, false)
		if err == nil {
			cut = sync.OnceFunc(closeAll)
			defer cut()
			err = r.offer(ctx, c, envFile, vars)
		}
		if err != nil { // a program can run already, with an older file: wait for it like after Ctrl-C
			fmt.Fprintf(r.out, "\n%v\nstop the program in your IDE, if it runs\n", err)
			var stop context.CancelFunc
			ctx, stop = context.WithCancel(ctx)
			stop()
		}
		return errors.Join(r.attend(ctx, lost, cut), err)
	})
}

// offer writes the file and says that the program can start, unless ploceus was asked to stop meanwhile.
func (r *replacement) offer(ctx context.Context, c Connection, envFile string, vars map[string]string) error {
	if c.PID != os.Getpid() {
		return fmt.Errorf("%s was connected by process %d meanwhile; end that and run this again", r.NS, c.PID)
	}
	if ctx.Err() == nil {
		if err := writeEnvFile(r.out, envFile, vars); err != nil {
			return err
		}
		fmt.Fprintf(r.out, "\nstart %s now, from your IDE, with that file. Ctrl-C gives it back.\n", r.Name)
	}
	return nil
}

// canWrite says whether writeEnvFile will work, and leaves what is there as it is.
func canWrite(file string) error {
	f, err := os.OpenFile(file, os.O_WRONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		if f, err = os.CreateTemp(filepath.Dir(file), ".ploceus-*"); err == nil {
			defer os.Remove(f.Name())
		}
	}
	if err != nil {
		return fmt.Errorf("can't write %s: %w", file, err)
	}
	return f.Close()
}

// localVariables points the variables at this machine. It returns the names it set and the services on another port.
func localVariables(vars map[string]string, ns string, ports map[string]int, forCommand bool) (set, moved []string, err error) {
	given, local := map[string]any{}, map[string]any{}
	for name, value := range vars {
		given[name] = value
	}
	overrides(given, ns, ports, local)
	for name, value := range local {
		vars[name] = fmt.Sprint(value)
	}
	spring, err := springOverrides(".", ns, ports)
	if err != nil {
		return nil, nil, err
	}
	if len(spring) > 0 {
		if vars[springKey], err = mergeSpring(vars[springKey], spring); err != nil {
			return nil, nil, err
		}
	}
	jar := filepath.Join(config.Home(), "connect", "names.jar")
	if err := os.WriteFile(jar, namesJar, 0o600); err != nil {
		return nil, nil, err
	}
	java, moved := javaOptions(jar, ports)
	const javaKey = "JAVA_TOOL_OPTIONS"
	vars[javaKey] = strings.TrimSpace(vars[javaKey] + " " + java)
	if forCommand { // the command also inherits what is set here
		vars[javaKey] = strings.TrimSpace(os.Getenv(javaKey) + " " + vars[javaKey])
	}
	return append(slices.Sorted(maps.Keys(local)), slices.Sorted(maps.Keys(spring))...), moved, nil
}

func writeEnvFile(out io.Writer, envFile string, vars map[string]string) error {
	var text strings.Builder
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		if strings.ContainsAny(vars[name], "\r\n") {
			fmt.Fprintf(out, "%s has several lines and is left out of the file\n", name)
			continue
		}
		fmt.Fprintf(&text, "%s=%s\n", name, vars[name])
	}
	if err := os.WriteFile(envFile, []byte(text.String()), 0o600); err != nil {
		return err
	}
	fmt.Fprintf(out, "written to %s; it can hold secrets, so keep it out of git\n", envFile)
	return nil
}

// ofTheMachine says whether the name of a variable belongs to the machine the command runs on: whoever sets it there
// can decide which program and which libraries run.
func ofTheMachine(name string) bool {
	name = strings.ToUpper(name)
	switch name {
	case "BASHOPTS", "BASH_ENV", "ENV", "HOME", "IFS", "LOGNAME", "PATH", "PWD", "SHELL", "SHELLOPTS", "TMPDIR", "USER":
		return true
	}
	// bash takes BASH_FUNC_ls%% as its command ls.
	return strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "DYLD_") || strings.HasPrefix(name, "BASH_FUNC_")
}

// runWith runs the command with the variables and waits for it, in the place of the workload when r is set.
func runWith(ctx context.Context, r *replacement, command []string, vars map[string]string) error {
	environ := os.Environ()
	for name, value := range vars {
		environ = append(environ, name+"="+value)
	}
	if r != nil {
		return r.run(ctx, func(ctx context.Context, lost <-chan error) error { return r.runCommand(ctx, lost, command, environ) })
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.Env = os.Stdin, os.Stdout, os.Stderr, environ
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { <-ctx.Done(); _ = cmd.Process.Signal(syscall.SIGTERM) }()
	if err := cmd.Wait(); ctx.Err() == nil {
		return err
	}
	return nil // stopping it was asked for
}
