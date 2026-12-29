package platform

import (
	"encoding/base64"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

const (
	hostsFolder = "node/var/lib/rancher/k3s/agent/etc/containerd/certs.d/registry.local:5000"
	openConfig  = "version: 0.1\nhttp:\n  addr: :5000\n"
	asksConfig  = "auth:\n  htpasswd: {realm: ploceus, path: /etc/docker/registry/htpasswd}\n"
)

func folders(t *testing.T, dir, sub string) string {
	t.Helper()
	all := filepath.Join(dir, sub)
	if err := os.MkdirAll(all, 0o700); err != nil {
		t.Fatal(err)
	}
	return all
}

// What local/up.sh asks of the node about the machine, before the rest of a fake docker. Beside its folder bin: "looked"
// is what the node says of the name of the machine, "gatewayed" what it says of the gateway, "system" the system of
// Docker. Without them it is a cluster without Docker Desktop, with no way round.
const fakeLooks = `f=${0%/*}/..
case "$*" in
*'nslookup host.docker.internal'*) cat $f/looked 2>/dev/null || printf '** server cannot find host.docker.internal: NXDOMAIN\nstatus 1\n'; exit 0;;
*'ip route'*) cat $f/gatewayed 2>/dev/null || printf 'gateway 172.30.77.1\nwget: cannot connect to remote host: Connection refused\nstatus 1\n'; exit 0;;
'info --format '*) cat $f/system 2>/dev/null || echo 'Debian GNU/Linux'; exit 0;;
esac
`

// The Service of Traefik: "policy" is its externalTrafficPolicy, and with "stubborn" a patch changes nothing.
const fakeTraefik = `f=${0%/*}/..
case "$*" in
*'get service traefik'*) cat $f/policy 2>/dev/null || echo Local; exit 0;;
*'patch service traefik'*) [ -e $f/stubborn ] || echo Local > $f/policy; exit 0;;
esac
`

// The registry of the fake. Its config.yml counts from a restart on, which makes running.yml of it.
const fakeDocker = `r=$d/registry
served() { echo "$r$(awk '$1 == "certificate:" {sub("/etc/docker/registry", "", $2); sub("/[^/]*$", "", $2); print $2}' $r/running.yml)/ca.pem"; }
code=0
# The containers and the volume with the images stay: nothing but a restart removes, stops or makes one.
case "$*" in
'volume '*|rm\ *ploceus-registry*|stop\ *ploceus-registry*|kill\ *ploceus-registry*|create\ *ploceus-registry*|run\ *'--name ploceus-registry '*) echo "the registry or its images: docker $*" >> $d/broken;;
esac
case "$*" in
*'cat /etc/rancher/k3s/k3s.yaml'*) echo 'server: https://127.0.0.1:6443';;
*--metadata-file*) echo "$DOCKER_AUTH_CONFIG" > $d/build-login; rm -f $d/empty; touch $d/pushed
  for a in "$@"; do [ "$last" = --metadata-file ] && echo '{"containerimage.digest":"DIGEST"}' > "$a"; last=$a; done;;
*' template ploceus '*) echo builder-part;;
*'curl -s -m 5'*) sent=$(cat); ca=
  for a; do url=$a; case $a in *:/registry-ca.pem:ro) ca=${a%:/registry-ca.pem:ro};; esac; done
  tls=$(grep -c '^  tls:' $r/running.yml)
  case $url in
  http:*) [ -z "$sent" ] || echo "the login over plain http" >> $d/broken
    [ $tls = 0 ] || { printf 400; exit; };;
  *) case " $* " in
    *' -k '*|*' --insecure '*) echo "a certificate that isn't checked" >> $d/broken;;
    *' --cacert /registry-ca.pem '*) ;;
    *) echo "https without the authority of the registry" >> $d/broken;;
    esac
    [ $tls != 0 ] && [ ! -e $d/mute-tls ] && grep -qxF -f "$(served)" "$ca" && ! { [ -e $d/ended ] && grep -qxF -f $d/ended "$(served)"; } || { printf 000; exit; };;
  esac
  case $url in */manifests/dev)
    [ ! -e $d/image-unanswered ] || { rm $d/image-unanswered; printf 000; exit; }
    case "$*" in *vnd.docker.distribution.manifest.v2+json*vnd.oci.image.manifest.v1+json*) ;; *) printf 404; exit;; esac
    [ ! -e $d/empty ] || grep -q '^auth:' $r/running.yml || { printf 404; exit; };;
  esac
  if ! grep -q '^auth:' $r/running.yml; then printf 200
  elif [ ! -e $d/refuses-login ] && [ "$sent" = "header = \"Authorization: Basic $(printf 'ploceus:%s' "$(cat $d/pw)" | base64)\"" ]; then printf 200
  else printf 401; fi
  exit;;
*' python3 '*) read -r password; echo "hash-of-$password";;
'cp '*/htpasswd' ploceus-registry:'*) sed 's/^hash-of-//' "$2" > $d/pw;;
'cp '*' ploceus-registry:/etc/docker/registry/config.yml') cp "$2" $r/config.yml;;
'cp '*' ploceus-registry:/etc/docker/registry/tls-'*) cp -Rp "$2" "$r/${3##*/}";;
'restart ploceus-registry') [ ! -e $d/restart-fails ] || { rm $d/restart-fails; exit 1; }; cp $r/config.yml $r/running.yml;;
'exec ploceus-k3s crictl info') [ -e $d/asked ] || { touch $d/asked; exit 1; }; rm -f $d/starting; exit;;
'exec ploceus-registry cat '*) cat "$r/${4#/etc/docker/registry/}"; exit;;
*' -i ploceus-k3s sh -c '*) [ ! -e $d/starting ] || echo "the node is written while k3s is starting" >> $d/broken
  sh -c "$(echo "$6" | sed "s#/etc/rancher#$d/node/etc/rancher#g; s#/var/lib/rancher#$d/node/var/lib/rancher#g")";;
'exec ploceus-k3s crictl pull '*) sh $d/pulls note; code=$?;;
*) exit;;
esac
# Whether the node still pulls, now and after a start of k3s, after every step of a cluster that ran before.
if [ -e $d/watch ]; then
  sh $d/pulls >/dev/null 2>&1 || echo "no pull after: $*" >> $d/broken
  sh $d/reboots >/dev/null 2>&1 || echo "no pull after a restart of k3s after: $*" >> $d/broken
fi
if [ -e $d/kill ]; then
  left=$(($(cat $d/kill) - 1)); echo $left > $d/kill
  [ $left != 0 ] || { rm $d/kill; kill -9 0; }
fi
exit $code`

// containerd: it asks the hosts of hosts.toml one after another.
const fakePulls = `r=$d/registry
served="$r$(awk '$1 == "certificate:" {sub("/etc/docker/registry", "", $2); sub("/[^/]*$", "", $2); print $2}' $r/running.yml)/ca.pem"
tls=$(grep -c '^  tls:' $r/running.yml)
hosts="$d/node/var/lib/rancher/k3s/agent/etc/containerd/certs.d/registry.local:5000/hosts.toml"
[ "$1" != note ] || echo "pulled $(sed -nE 's/^\[host\."(https?):[^"]*"\]$/\1/p' $hosts | tr '\n' ' ')from $([ $tls = 0 ] && echo plain || echo tls), trusting $(cat $d/node/etc/rancher/k3s/registry-ca.pem 2>/dev/null | wc -l | tr -d ' ')" >> $d/calls
[ ! -e $d/down ] || { echo 'context deadline exceeded' >&2; exit 1; }
[ ! -e $d/only-both ] || grep -q '"http:' $hosts || { echo 'context deadline exceeded' >&2; exit 1; }
# <url> <file of the authority> <Authorization>
ask() {
  case $1 in
  https:*) [ $tls != 0 ] && [ ! -e $d/refuses-ca ] && [ -n "$2" ] && grep -qxF -f "$served" "$d/node$2" || return 1;;
  http:*) [ -z "$2" ] || echo "the authority at an entry for http" >> $d/broken
    [ $tls = 0 ] || return 1
    [ -z "$3" ] || grep -q '^auth:' $r/running.yml || echo "the login over plain http to an open registry" >> $d/broken;;
  esac
  ! grep -q '^auth:' $r/running.yml || [ "$3" = "Basic $(printf 'ploceus:%s' "$(cat $d/pw)" | base64)" ]
}
# Reads "url|authority|Authorization" per host, in the order that they are asked. A host without the image doesn't end
# it. As containerd 1.7 does, it tells the first thing that went wrong, and "not found" only when nothing else did.
pull() {
  wrong=
  while IFS='|' read -r url ca auth; do
    [ -n "$url" ] || continue
    if ask "$url" "$ca" "$auth"; then
      [ -e $d/empty ] || exit 0
    elif [ -z "$wrong" ]; then
      case $tls$url in
      0https:*) wrong='http: server gave HTTP response to HTTPS client';;
      0*) wrong='unexpected status from HEAD request: 401 Unauthorized';;
      *http:*) wrong='unexpected status from HEAD request: 400 Bad Request';;
      *) wrong='tls: failed to verify certificate: x509: certificate signed by unknown authority';;
      esac
    fi
  done
  echo "${wrong:-code = NotFound desc = registry.local:5000/ploceus/ploceus:dev: not found}" >&2; exit 1
}
`

const fakeContainerd = `pull <<E
$(awk -F'"' '/^\[host\."[^"]*"\]$/ {if (url) print url "|" ca "|" auth; url=$2; ca=auth=""} /^\[host\./ {inside=1} inside && /^  ca = / {ca=$2} /^  Authorization = / {auth=$2} END {print url "|" ca "|" auth}' "$hosts")
E`

// k3s: at its start it takes the endpoints, their authorities and their logins from the file that config.yaml names.
const fakeReboot = `file=$(sed -n 's/^private-registry: //p' $d/node/etc/rancher/k3s/config.yaml)
[ -n "$file" ] || exit 0
pull <<E
$(jq -r '.configs as $c | .mirrors[].endpoint[] | . as $url | ($c[sub("^[a-z]*://"; "")] // {}) | "\($url)|\(.tls.ca_file // "")|\(if .auth then "Basic " + (.auth.username + ":" + .auth.password | @base64) else "" end)"' "$d/node$file")
E`

// openssl, faked: every key and certificate is a line of its own, so that one can be told from another. $d/ending names
// an authority that ends within a month.
const fakeOpenssl = `n=$(cat $d/made 2>/dev/null || echo 0); n=$((n + 1)); echo $n > $d/made
kind=builder; case $PWD in */registry-tls.new) kind=registry;; esac
for a in "$@"; do
  case $last in
  -keyout) echo "$kind-PRIVATE-$n" > "$a";;
  -out) case "$*" in *'req -x509'*) echo "$kind-authority-$n";; *) echo "$kind-certificate-$n";; esac > "$a";;
  -in) in=$a;;
  esac
  last=$a
done
case "$*" in
*-checkend*) ! { [ -e $d/ending ] && grep -qxF -f $d/ending "$in"; };;
*-fingerprint*) echo "sha256 Fingerprint=$(cksum < "$in" | cut -d' ' -f1)";;
*'rand -hex 24') echo 0a1b2c3d;;
*'rand -hex 16') echo 5ec0ede0;;
rand*) echo feedface;;
esac`

// What the scripts ask of the cluster about sign-in. In $d, each only when the cluster has it: "settings" (login.yaml),
// "client-secret", "word", "secret-made" and "server-started". "unreadable" names a call that the API server refuses; with "no-pod", the pod of the
// server is just being replaced.
const fakeSignIn = `[ ! -f $d/unreadable ] || case "$*" in *"$(cat $d/unreadable)"*) exit 1;; esac
# Another content is another Secret, as an immutable one is only ever replaced.
version() { cksum < $d/client-secret | cut -d' ' -f1; }
held() { jq -n --rawfile s $d/$1 "{data: {\"$2\": (\$s | @base64)}}"; }
case "$*" in
*'get ingress/server networkpolicy/address'*) [ ! -f $d/ingress ] || echo ingress.networking.k8s.io/server
  [ ! -f $d/policy-address ] || echo networkpolicy.networking.k8s.io/address; exit 0;;
*'apply -f local/address.yaml') touch $d/policy-address $d/ingress; exit;;
*'delete ingress server'*) rm -f $d/ingress; exit;;
*'delete networkpolicy address'*) rm -f $d/policy-address; exit;;
*'delete pod server-0'*--ignore-not-found*) exit 0;;
*'delete pod server-0'*) [ ! -f $d/no-pod ] || { echo 'Error from server (NotFound): pods "server-0" not found' >&2; exit 1; }; exit 0;;
*'get configmap ploceus-login'*) [ ! -f $d/settings ] || jq -Rs '{data: {"login.yaml": .}}' $d/settings; exit;;
*'get secret ploceus-login'*creationTimestamp*) cat $d/secret-made 2>/dev/null; exit 0;;
*'get pod server-0'*creationTimestamp*) cat $d/server-started 2>/dev/null; exit 0;;
*'get secret ploceus-login'*) [ -f $d/client-secret ] || exit 0
  object() { jq --arg v "$(version)" '. + {metadata: {uid: ("uid-" + $v), resourceVersion: $v}}'; }
  [ ! -f $d/keyless ] || { echo '{"data":{}}' | object; exit; }
  held client-secret "$(cat $d/under 2>/dev/null || echo client-secret)" | object; exit;;
*'delete --raw /api/v1/namespaces/ploceus-system/secrets/ploceus-login -f -')
  [ -f $d/client-secret ] && [ "$(jq -c .preconditions)" = "{\"uid\":\"uid-$(version)\",\"resourceVersion\":\"$(version)\"}" ] ||
    { echo 'Error from server (Conflict): Precondition failed' >&2; exit 1; }
  rm -f $d/client-secret $d/keyless; exit;;
*'get secret stand-in-word'*'-o name') [ ! -f $d/word ] || echo secret/stand-in-word; exit;;
*'get secret stand-in-word'*) held word word; exit;;
*'delete secret ploceus-login'*--ignore-not-found*) rm -f $d/client-secret $d/keyless; exit;;
*'delete secret ploceus-login'*) rm $d/client-secret; rm -f $d/keyless; exit;;
*'rollout status statefulset/server'*) [ ! -f $d/stuck ]; exit;;
*'create -f -') made=$(cat); name=$(jq -r .metadata.name <<<"$made"); file=client-secret; [ $name != stand-in-word ] || file=word # also the key
  [ ! -f $d/refuses-create ] || { echo refused >&2; exit 1; }
  [ ! -f $d/$file ] || { echo "$name already exists" >&2; exit 1; }
  jq -j --arg key $file '.stringData[$key] // ""' <<<"$made" > $d/$file
  echo "created $name immutable=$(jq -r .immutable <<<"$made")" >> $d/calls; exit;;
esac
`

// signedIn is a fake kubectl of a script that only asks about sign-in.
func signedIn(t *testing.T, dir string) {
	t.Helper()
	write(t, filepath.Join(dir, "bin/kubectl"), "#!/bin/bash\nd='"+dir+"'\necho \"kubectl $*\" >> $d/calls\n"+fakeSignIn)
}

// withStandIn makes every run of local/up.sh in this test ask for the stand-in, as CI does.
func withStandIn(t *testing.T) {
	t.Helper()
	t.Setenv("PLOCEUS_STAND_IN", "1")
}

// cluster fakes what local/up.sh asks of docker, openssl and kubectl, for a new cluster. In dir: registry/ is the
// container of the registry, node/ the files of the node, "pw" the password that the registry takes, "secret" the Secret
// that the cluster has, "broken" what must never happen.
func cluster(t *testing.T) (dir string, calls func() string) {
	t.Helper()
	dir, calls = checkout(t, map[string]string{"openssl": "", "go": "", "helm": "", "sleep": "", "docker": "", "kubectl": "", "curl": ""})
	script := func(file, body string) {
		write(t, filepath.Join(dir, file), "#!/bin/bash\nd='"+dir+"'\n"+body+"\n")
	}
	fake := func(name, body string) { script("bin/"+name, "echo \""+name+" $*\" >> $d/calls\n"+body) }
	fake("docker", fakeLooks+strings.Replace(fakeDocker, "DIGEST", digest, 1))
	fake("openssl", fakeOpenssl)
	fake("curl", fakeCurl)
	before(t, dir, fakeAddressSetting)
	fake("kubectl", fakeTraefik+fakeSignIn+`case "$*" in
*'get secret registry-login'*) [ ! -f $d/secret ] || cat $d/secret;;
*'get secret'*' -o json') echo '{}';;
*'apply -f -') cat >/dev/null;;
esac`)
	script("pulls", fakePulls+fakeContainerd)
	script("reboots", fakePulls+fakeReboot)
	// k3s writes no hosts.toml for local/registries.yaml, which names the address that containerd would ask anyway.
	folders(t, dir, "node/etc/rancher/k3s")
	write(t, filepath.Join(dir, "starting"), "")
	write(t, filepath.Join(folders(t, dir, "registry"), "config.yml"), openConfig)
	write(t, filepath.Join(dir, "registry/running.yml"), openConfig)
	write(t, filepath.Join(dir, "empty"), "")
	return dir, calls
}

// The address answers only with both objects of local/address.yaml, and settings that name it: those that the chart got
// last, or those of elsewhere. With "mute" it never does.
const fakeCurl = `if [ -e $d/ingress ] && [ -e $d/policy-address ] && [ ! -e $d/mute ] &&
  grep -qs ui.ploceus.localhost $d/address-setting $d/settings; then printf 200; else printf 404; fi`

// What helm is given of the sign-in settings: their address is kept in "address-setting", and "settings" of the cluster
// gets those of the stand-in, or none. Those of another provider are there already.
const fakeAddressSetting = `*'upgrade --install ploceus'*) for a; do case $a in
  login.address=*) echo "${a#login.address=}" > $d/address-setting;;
  */local/stand-in.yaml:/login.yaml:ro) printf '` + atStandIn + `' > $d/settings;;
  *:/login.yaml:ro) [ "$(cat "${a%:/login.yaml:ro}")" != 'login: {}' ] || { echo '{}' > $d/settings; rm -f $d/address-setting; };;
  esac; done;;`

// before puts a case before those of the fake docker.
func before(t *testing.T, dir, what string) {
	t.Helper()
	file := filepath.Join(dir, "bin/docker")
	write(t, file, strings.Replace(read(t, file), "code=0\n", "code=0\ncase \"$*\" in\n"+what+"\nesac\n", 1))
}

func basic(password string) string {
	return base64.StdEncoding.EncodeToString([]byte("ploceus:" + password))
}

// runs makes of a new cluster one that runs over plain http, with a registry that asks, and images.
func runs(t *testing.T, dir string) {
	t.Helper()
	login := `{"auths":{"registry.local:5000":{"auth":"` + basic("held") + `"}}}`
	write(t, filepath.Join(dir, ".state/registry.json"), login)
	write(t, filepath.Join(dir, "pw"), "held\n")
	for _, file := range []string{"registry/config.yml", "registry/running.yml"} {
		write(t, filepath.Join(dir, file), openConfig+asksConfig)
	}
	_ = os.Remove(filepath.Join(dir, "starting"))
	write(t, filepath.Join(folders(t, dir, hostsFolder), "hosts.toml"), "[host]\n[host.\"http://registry.local:5000/v2\"]\n  capabilities = [\"pull\", \"resolve\"]\n"+
		"[host.\"http://registry.local:5000/v2\".header]\n  Authorization = \"Basic "+basic("held")+"\"\n")
	write(t, filepath.Join(dir, "node/etc/rancher/k3s/login.yaml"), `{"mirrors":{"registry.local:5000":{"endpoint":["http://registry.local:5000"]}},"configs":{"registry.local:5000":{"auth":{"username":"ploceus","password":"held"}}}}`)
	write(t, filepath.Join(dir, "node/etc/rancher/k3s/config.yaml"), "private-registry: "+"/etc/rancher/k3s/login.yaml\n")
	_ = os.Remove(filepath.Join(dir, "empty"))
	write(t, filepath.Join(dir, "watch"), "")
}

func up(t *testing.T, dir string) string {
	t.Helper()
	out, err := run(dir, "local/up.sh")
	if err != nil {
		t.Fatalf("%v: %s\n%s", err, out, read(t, filepath.Join(dir, "calls")))
	}
	return out
}

func nothingBroke(t *testing.T, dir string) {
	t.Helper()
	if broken, err := os.ReadFile(filepath.Join(dir, "broken")); err == nil {
		t.Errorf("%s", broken)
	}
}

// served is the authority of what the registry shows.
func served(t *testing.T, dir string) string {
	t.Helper()
	_, rest, ok := strings.Cut(read(t, filepath.Join(dir, "registry/running.yml")), "certificate: /etc/docker/registry/")
	if !ok {
		t.Fatal("the registry has no certificate")
	}
	line, _, _ := strings.Cut(rest, "\n")
	return read(t, filepath.Join(dir, "registry", filepath.Dir(line), "ca.pem"))
}

func hostsOverTLS(auth string) string {
	return "server = \"https://registry.local:5000\"\nca = \"/etc/rancher/k3s/registry-ca.pem\"\n" +
		"[host.\"https://registry.local:5000/v2\"]\n  capabilities = [\"pull\", \"resolve\"]\n  ca = \"/etc/rancher/k3s/registry-ca.pem\"\n" +
		"[host.\"https://registry.local:5000/v2\".header]\n  Authorization = \"Basic " + auth + "\"\n"
}

// switched says what every run that ends well leaves: a registry that asks over TLS, a node that knows no other way,
// and the authority in this checkout.
func switched(t *testing.T, dir string) {
	t.Helper()
	_, auth := secrets(t, dir)
	authority := served(t, dir)
	config := read(t, filepath.Join(dir, "registry/running.yml"))
	if !strings.HasPrefix(config, "version: 0.1\nhttp:\n  tls:\n    certificate: /etc/docker/registry/tls-") || !strings.HasSuffix(config, "  addr: :5000\n"+asksConfig) ||
		strings.Count(config, "tls:") != 1 {
		t.Errorf("the registry:\n%s", config)
	}
	if got := read(t, filepath.Join(dir, hostsFolder, "hosts.toml")); got != hostsOverTLS(auth) {
		t.Errorf("hosts.toml: %q", got)
	}
	for _, file := range []string{"node/etc/rancher/k3s/registry-ca.pem", ".state/registry-ca.pem"} {
		if got := read(t, filepath.Join(dir, file)); got != authority {
			t.Errorf("%s: %q, served %q", file, got, authority)
		}
	}
	k3s := read(t, filepath.Join(dir, "node/etc/rancher/k3s/registry.yaml"))
	if strings.Contains(k3s, "http:") || !strings.Contains(k3s, `"ca_file": "/etc/rancher/k3s/registry-ca.pem"`) {
		t.Errorf("registry.yaml: %s", k3s)
	}
	if got := read(t, filepath.Join(dir, "node/etc/rancher/k3s/config.yaml")); got != "private-registry: /etc/rancher/k3s/registry.yaml\n" {
		t.Errorf("config.yaml: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "node/etc/rancher/k3s/login.yaml")); !os.IsNotExist(err) {
		t.Errorf("login.yaml: %v", err)
	}
	// The key is on no file of this machine.
	err := filepath.WalkDir(filepath.Join(dir, ".state"), func(file string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.Contains(read(t, file), "registry-PRIVATE") {
			t.Errorf("the key is in %s", file)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Catches: an order that stops pulls or sends the login before the certificate is checked; a login or the key in a
// command or in what is printed; a k3s that is restarted; and a second run that restarts the registry.
func TestUpLocksTheRegistryLast(t *testing.T) {
	dir, calls := cluster(t)
	out := up(t, dir)
	password, auth := secrets(t, dir)
	all := calls()
	rest := all
	for _, want := range []string{
		"ploceus-registry:/etc/docker/registry/tls-",
		"certs.d/registry.local:5000/hosts.toml.new && mv",
		"ploceus-registry:/etc/docker/registry/config.yml\n",
		"docker restart ploceus-registry\n",
		"pulled https from tls, trusting 1\n",
		"--show-only templates/builder.yaml",
		"--metadata-file",
		"create secret generic registry-login --type=kubernetes.io/dockerconfigjson --from-file=.dockerconfigjson=",
		"rollout status statefulset/server",
		"registry.login.yml ploceus-registry:/etc/docker/registry/config.yml\n",
		"docker restart ploceus-registry\n",
		"crictl pull registry.local:5000/ploceus/ploceus:dev\n",
	} {
		i := strings.Index(rest, want)
		if i < 0 {
			t.Fatalf("no %q, or out of order, in\n%s", want, all)
		}
		rest = rest[i+len(want):]
	}
	for _, secret := range []string{password, auth, "registry-PRIVATE", "builder-PRIVATE"} {
		if strings.Contains(all, secret) || strings.Contains(out, secret) {
			t.Errorf("%q in an argument or the output:\n%s\n%s", secret, all, out)
		}
	}
	for _, line := range strings.Split(all, "\n") {
		if strings.HasPrefix(line, "docker ") && (strings.Contains(line, "ploceus-k3s") && !strings.HasPrefix(line, "docker exec ") && !strings.HasPrefix(line, "docker inspect ") && line != "docker start ploceus-registry ploceus-k3s") {
			t.Errorf("makes or restarts: %s", line)
		}
	}
	switched(t, dir)
	nothingBroke(t, dir)
	keys, _ := filepath.Glob(filepath.Join(dir, "registry/tls-*/key.pem"))
	if len(keys) != 1 {
		t.Fatalf("keys: %v", keys)
	}
	if info, err := os.Stat(keys[0]); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the key: %v %v", info, err)
	}
	for _, file := range []string{".state/registry.json", "node/etc/rancher/k3s/registry.yaml", hostsFolder + "/hosts.toml"} {
		if info, err := os.Stat(filepath.Join(dir, file)); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", file, info, err)
		}
	}
	if got := read(t, filepath.Join(dir, "build-login")); !strings.Contains(got, auth) {
		t.Errorf("the build got %q", got)
	}

	was, authority := len(all), served(t, dir)
	up(t, dir)
	switched(t, dir)
	if again, _ := secrets(t, dir); again != password || served(t, dir) != authority || strings.Contains(calls()[was:], "restart ploceus-registry") ||
		strings.Contains(calls()[was:], "python3") || strings.Contains(calls()[was:], " ploceus-registry:/etc/docker/registry/") {
		t.Errorf("a second run changes the login, the certificate or the registry:\n%s", calls()[was:])
	}
}

// Catches: a way over that stops pulls or forgets the images, and an up.sh from before TLS that puts plain http back:
// its first write on the node has to fail.
func TestARunningClusterGetsTLS(t *testing.T) {
	dir, calls := cluster(t)
	runs(t, dir)
	up(t, dir)
	switched(t, dir)
	nothingBroke(t, dir)
	if all := calls(); regexpFirst(all, "/htpasswd ploceus-registry:", "pulled ") != "/htpasswd ploceus-registry:" {
		t.Errorf("the node's pull comes before the registry takes its login:\n%s", all)
	} else if !strings.Contains(all, "pulled https http from plain, trusting 1\n") {
		t.Errorf("the registry changes before the node pulled with both ways:\n%s", all)
	} else if !strings.Contains(all, "pulled https http from tls, trusting 1\n") {
		t.Errorf("the node drops the old way before it pulled over TLS:\n%s", all)
	}
	// The line of the older up.sh, for the file that it writes first.
	file := filepath.Join(dir, "node/etc/rancher/k3s/login.yaml")
	old := exec.Command("sh", "-c", "cat > "+file+".new && mv "+file+".new "+file)
	old.Stdin = strings.NewReader("{}")
	if out, err := old.CombinedOutput(); err == nil {
		t.Errorf("an older up.sh writes login.yaml: %s", out)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("login.yaml is back")
	}
}

// Catches: an open registry with images that counts as a new one, so that it changes although its node can't pull. It
// says so for an OCI image that isn't asked for as such, and a busy machine gives no answer at first.
func TestAnOpenRegistryWithImagesIsNoNewOne(t *testing.T) {
	dir, calls := cluster(t)
	_ = os.Remove(filepath.Join(dir, "empty"))
	write(t, filepath.Join(dir, "image-unanswered"), "")
	write(t, filepath.Join(dir, "down"), "")
	out, err := run(dir, "local/up.sh")
	if err == nil || !strings.Contains(out, "the node can't pull from the registry: the registry is as before; run local/up.sh again") {
		t.Errorf("%v: %s", err, out)
	}
	if strings.Contains(calls(), "docker restart ploceus-registry") {
		t.Errorf("the registry changed:\n%s", calls())
	}
	if _, err := os.Stat(filepath.Join(dir, "image-unanswered")); err == nil {
		t.Error("the registry isn't asked for the image")
	}
	nothingBroke(t, dir)
}

// regexpFirst gives the one of these that comes first in all.
func regexpFirst(all string, these ...string) (first string) {
	at := len(all)
	for _, one := range these {
		if i := strings.Index(all, one); i >= 0 && i < at {
			at, first = i, one
		}
	}
	return first
}

// ends makes of a cluster that runs over TLS one whose authority ends within a month.
func ends(t *testing.T, dir string) (authority string) {
	t.Helper()
	runs(t, dir)
	up(t, dir)
	authority = served(t, dir)
	write(t, filepath.Join(dir, "ending"), authority)
	return authority
}

// killedAt runs local/up.sh and kills it, with no trap, after the step'th call of docker that can change something. It
// gives how many of those calls were left: none when the run was killed.
func killedAt(t *testing.T, dir string, step int) (left int) {
	t.Helper()
	write(t, filepath.Join(dir, "kill"), strconv.Itoa(step))
	cmd := exec.Command(filepath.Join(dir, "local/up.sh"))
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(dir, "bin")+":"+os.Getenv("PATH"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := cmd.CombinedOutput()
	raw, read := os.ReadFile(filepath.Join(dir, "kill"))
	if errors.Is(read, fs.ErrNotExist) {
		return 0
	}
	left, bad := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || bad != nil {
		t.Fatalf("%v %v: %s", err, bad, out)
	}
	return left
}

// Catches: a run that is stopped at some step and leaves a node that doesn't pull, or a state that the next run can't
// finish.
func TestUpStoppedAnywhereIsFinishedByTheNext(t *testing.T) {
	for name, start := range map[string]func(*testing.T, string){
		"a new cluster":      func(*testing.T, string) {},
		"one that runs":      runs,
		"a certificate ends": func(t *testing.T, dir string) { ends(t, dir) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, _ := cluster(t)
			start(t, dir)
			const many = 1000
			steps := many - killedAt(t, dir, many)
			if steps < 10 {
				t.Fatalf("%d steps only", steps)
			}
			for step := 1; step <= steps; step++ {
				t.Run(strconv.Itoa(step), func(t *testing.T) {
					t.Parallel()
					dir, calls := cluster(t)
					start(t, dir)
					if killedAt(t, dir, step) != 0 {
						t.Fatalf("not stopped:\n%s", calls())
					}
					nothingBroke(t, dir)
					if out, err := run(dir, "local/up.sh"); err != nil {
						t.Fatalf("%v: %s\n%s", err, out, calls())
					}
					switched(t, dir)
					nothingBroke(t, dir)
					if t.Failed() {
						t.Log(calls())
					}
				})
			}
		})
	}
}

// Catches: a gate that leaves a registry that is open, without the way it had, or that the node can't pull from.
func TestUpPutsBackWhatWasThere(t *testing.T) {
	for name, c := range map[string]struct {
		trouble, said string
		nodeAsItWas   bool
	}{
		"a node that can't pull":                   {"down", "the node can't pull from the registry", true},
		"a node that refuses the authority":        {"refuses-ca", "the node can't pull over TLS", false},
		"no answer over TLS":                       {"mute-tls", "the registry doesn't answer over TLS, see docker logs ploceus-registry", false},
		"a login not taken over TLS":               {"refuses-login", "the registry doesn't take the login over TLS", false},
		"a restart that fails":                     {"restart-fails", "stopped on the way to TLS", false},
		"a node that needs the way it had":         {"only-both", "the node can't pull over TLS only", false},
		"a new cluster that refuses the authority": {"refuses-ca", "the node can't pull over TLS only", false},
	} {
		t.Run(name, func(t *testing.T) {
			dir, calls := cluster(t)
			if !strings.HasPrefix(name, "a new") {
				runs(t, dir)
			}
			config := read(t, filepath.Join(dir, "registry/running.yml"))
			hosts, _ := os.ReadFile(filepath.Join(dir, hostsFolder, "hosts.toml")) // none on a new cluster
			_ = os.Remove(filepath.Join(dir, "watch"))                             // the trouble itself stops pulls for a moment: what counts is what is left
			write(t, filepath.Join(dir, c.trouble), "")
			out, err := run(dir, "local/up.sh")
			if err == nil || !strings.Contains(out, c.said+": the registry is as before; run local/up.sh again") {
				t.Errorf("%v: %s", err, out)
			}
			for _, file := range []string{"registry/config.yml", "registry/running.yml"} {
				if got := read(t, filepath.Join(dir, file)); got != config {
					t.Errorf("%s:\n%s\n%s", file, got, calls())
				}
			}
			if c.nodeAsItWas && read(t, filepath.Join(dir, hostsFolder, "hosts.toml")) != string(hosts) {
				t.Errorf("the node:\n%s", read(t, filepath.Join(dir, hostsFolder, "hosts.toml")))
			}
			if c.nodeAsItWas && read(t, filepath.Join(dir, "node/etc/rancher/k3s/config.yaml")) != "private-registry: /etc/rancher/k3s/login.yaml\n" {
				t.Error("config.yaml names another file")
			}
			if _, err := os.Stat(filepath.Join(dir, "node/etc/rancher/k3s/login.yaml.new")); err == nil {
				t.Error("an older up.sh is blocked, although nothing changed")
			}
			if strings.Contains(calls(), "--metadata-file") {
				t.Errorf("goes on:\n%s", calls())
			}
			if c.trouble != "down" && !strings.HasPrefix(name, "a new") { // images are there, and have to be pulled
				for _, pull := range []string{"pulls", "reboots"} {
					if out, err := exec.Command(filepath.Join(dir, pull)).CombinedOutput(); err != nil {
						t.Errorf("%s: %v %s", pull, err, out)
					}
				}
			}
			nothingBroke(t, dir)
		})
	}
}

// Catches: a renewal that stops pulls, as the node has to trust the authority of before until the registry shows the
// new one, and one that never ends because the certificate of before has ended.
func TestARenewalTrustsBothThenTheNewOne(t *testing.T) {
	for name, ended := range map[string]bool{"within its last month": false, "past its end": true} {
		t.Run(name, func(t *testing.T) {
			dir, calls := cluster(t)
			old := ends(t, dir)
			if ended {
				write(t, filepath.Join(dir, "ended"), old)
				_ = os.Remove(filepath.Join(dir, "watch"))
			}
			was := len(calls())
			up(t, dir)
			switched(t, dir)
			nothingBroke(t, dir)
			if served(t, dir) == old {
				t.Error("the same certificate")
			}
			got := calls()[was:]
			if !ended && regexpFirst(got, "pulled https from tls, trusting 2\n", "docker restart ploceus-registry\n") != "pulled https from tls, trusting 2\n" {
				t.Errorf("the node doesn't trust both before the switch:\n%s", got)
			}
		})
	}
}
