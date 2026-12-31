package platform

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const (
	pageAt   = "login.address=http://ui.ploceus.localhost:18088"
	closedAt = "login.address=http://127.0.0.1:18091"
	applied  = "kubectl apply -f local/address.yaml\n"
	ofGitHub = "clientID: app\naddress: http://ui.ploceus.localhost:18088\ninsecure: true\n" +
		"authorize: https://github.com/login/oauth/authorize\ntoken: https://github.com/login/oauth/access_token\napi: https://api.github.com\n"
)

// inTheWay makes "server check" of a fake cluster say this and fail; empty: it passes again.
func inTheWay(t *testing.T, dir, line string) {
	t.Helper()
	body := ""
	if line != "" {
		body = "case \"$1 $2\" in 'server check') echo '" + line + "'; exit 1;; esac\n"
	}
	write(t, filepath.Join(dir, "ploceus"), "#!/bin/sh\necho \"ploceus $*\" >> '"+dir+"/calls'\n"+body)
}

func present(dir, file string) bool {
	_, err := os.Stat(filepath.Join(dir, file))
	return err == nil
}

func isOpen(t *testing.T, dir string, want bool) {
	t.Helper()
	setting := strings.TrimSpace(read(t, filepath.Join(dir, "address-setting")))
	wanted := "http://127.0.0.1:18091"
	if want {
		wanted = "http://ui.ploceus.localhost:18088"
	}
	if present(dir, "ingress") != want || present(dir, "policy-address") != want || setting != wanted {
		t.Errorf("open %v: ingress %v, policy %v, setting %s", want, present(dir, "ingress"), present(dir, "policy-address"), setting)
	}
}

func inOrder(t *testing.T, all string, these ...string) {
	t.Helper()
	rest := all
	for _, want := range these {
		i := strings.Index(rest, want)
		if i < 0 {
			t.Fatalf("no %q, or out of order, in\n%s", want, all)
		}
		rest = rest[i+len(want):]
	}
}

// Catches: an address that opens before anybody looked, or whose Ingress stands before the server answers at its name;
// and a second run that closes it in between.
func TestUpOpensTheAddressAndLeavesItOpen(t *testing.T) {
	withStandIn(t)
	t.Setenv("PLOCEUS_ADDRESS", "http://left-in-a-shell") // what up.sh gives chart.sh is its own only
	dir, calls := cluster(t)
	out := up(t, dir)
	isOpen(t, dir, true)
	inOrder(t, calls(), "rollout status statefulset/server", "ploceus server check http://ui.ploceus.localhost:18088\n", pageAt,
		"delete pod server-0", "rollout status statefulset/server", applied, "curl ")
	if strings.Index(calls(), applied) < strings.Index(calls(), pageAt) {
		t.Errorf("the Ingress before the setting:\n%s", calls())
	}
	if !strings.Contains(out, "The page of the server is at http://ui.ploceus.localhost:18088/") {
		t.Error(out)
	}
	was := len(calls())
	up(t, dir)
	isOpen(t, dir, true)
	if strings.Contains(calls(), "left-in-a-shell") {
		t.Errorf("an address of the shell reached the chart:\n%s", calls())
	}
	if again := calls()[was:]; strings.Contains(again, "delete ingress") || strings.Contains(again, "delete pod server-0") || strings.Contains(again, closedAt) || !strings.Contains(again, pageAt) {
		t.Errorf("the second run:\n%s", again)
	}
}

// Catches: an address that opens with something in the way, also when the check could only not read; a run that fails
// although nothing was open; and one that doesn't say what is in the way, or who gets in meanwhile.
func TestUpLeavesAClosedAddressClosed(t *testing.T) {
	for name, c := range map[string]struct {
		line, looked, gatewayed, settings, secret, said, who string
	}{
		"something in the way":    {line: "Namespace demo: in the way", said: "Namespace demo: in the way", who: "./ploceus ui --cluster"},
		"a check that can't read": {line: "could not read the pods: MARK", said: "could not read the pods: MARK", who: "./ploceus ui --cluster"},
		"a way that no rule closes": {looked: nothing, gatewayed: "gateway 172.30.77.1\nwget: server returned error: HTTP/1.1 404 Not Found\nstatus 1\n",
			said: "nothing keeps them from it", who: "./ploceus ui --cluster"},
		"network.machine not in force": {looked: named, said: "network.machine of the chart isn't " + machineAt + ":18088", who: "./ploceus ui --cluster"},
		"GitHub": {line: "Namespace demo: in the way", settings: ofGitHub, secret: "real", said: "Namespace demo: in the way",
			who: "nobody gets in, as the page answers only at its own address"},
		"GitHub without a secret": {settings: ofGitHub, said: "the cluster has no client secret of the provider", who: "nobody gets in"},
		"GitHub with another address": {settings: strings.Replace(ofGitHub, "address: http://ui.ploceus.localhost:18088", "address: http://127.0.0.1:18091", 1),
			secret: "real", said: "give the page the address http://127.0.0.1:18091", who: "nobody gets in"},
		"a secret that isn't the stand-in's": {settings: atStandIn, secret: "real", said: "the client secret of the cluster isn't the stand-in's", who: "nobody gets in, as sign-in is off"},
	} {
		t.Run(name, func(t *testing.T) {
			if c.settings == "" || c.settings == atStandIn {
				withStandIn(t)
			}
			dir, calls := cluster(t)
			if c.line != "" {
				inTheWay(t, dir, c.line)
			}
			for file, text := range map[string]string{"looked": c.looked, "gatewayed": c.gatewayed, "settings": c.settings, "client-secret": c.secret} {
				if text != "" {
					write(t, filepath.Join(dir, file), text)
				}
			}
			out := up(t, dir)
			if !strings.Contains(out, "stays closed") || !strings.Contains(out, c.said) || !strings.Contains(out, c.who) ||
				(c.secret == "real" && c.settings == atStandIn && strings.Contains(out, "gets in, with:")) {
				t.Error(out)
			}
			// What brings the next run here: without the variable it removes the stand-in.
			if standIn := c.settings == "" || c.settings == atStandIn; strings.Contains(out, "this is solved and PLOCEUS_STAND_IN=1 local/up.sh ran again") != standIn {
				t.Error(out)
			}
			if all := calls(); strings.Contains(all, applied) || strings.Contains(all, pageAt) || present(dir, "ingress") || present(dir, "policy-address") {
				t.Errorf("opened:\n%s", all)
			}
		})
	}
}

// Catches: a network.machine that is in force taken for one that isn't, and settings of GitHub that are changed.
func TestUpOpensWithTheWayClosedAndWithGitHub(t *testing.T) {
	t.Run("network.machine", func(t *testing.T) {
		withStandIn(t)
		dir, _ := cluster(t)
		write(t, filepath.Join(dir, "looked"), named)
		file := filepath.Join(dir, "bin/kubectl")
		write(t, file, strings.Replace(read(t, file), "f=${0%/*}/..\n",
			"f=${0%/*}/..\ncase \"$*\" in *'get configmap server-deploys'*) echo '{\"data\":{\"PLOCEUS_MACHINE\":\""+machineAt+":18088\"}}'; exit;; esac\n", 1))
		up(t, dir)
		isOpen(t, dir, true)
	})
	t.Run("GitHub", func(t *testing.T) {
		dir, calls := cluster(t)
		write(t, filepath.Join(dir, "settings"), ofGitHub)
		write(t, filepath.Join(dir, "client-secret"), "real")
		up(t, dir)
		if all := calls(); !present(dir, "ingress") || !present(dir, "policy-address") || strings.Contains(all, "login.address=") {
			t.Errorf("%s", all)
		}
		// With something in the way it closes, and the settings stay.
		inTheWay(t, dir, "Namespace demo: in the way")
		out, err := run(dir, "local/up.sh")
		if err == nil || !strings.Contains(out, "was open and is closed now") || present(dir, "ingress") || present(dir, "policy-address") ||
			strings.Contains(calls(), "login.address=") {
			t.Errorf("%v %s", err, out)
		}
	})
}

// Catches: an open address that stays open with something in the way, or closes in the wrong order, so that for a moment
// more than Traefik reaches the server; and a run that ends well.
func TestUpClosesAnOpenAddress(t *testing.T) {
	withStandIn(t)
	dir, calls := cluster(t)
	up(t, dir)
	inTheWay(t, dir, "Ingress tools/x: takes the host of the address")
	was := len(calls())
	out, err := run(dir, "local/up.sh")
	if err == nil || !strings.Contains(out, "was open and is closed now") || !strings.Contains(out, "Ingress tools/x: takes the host of the address") {
		t.Errorf("%v %s", err, out)
	}
	isOpen(t, dir, false)
	inOrder(t, calls()[was:], "ploceus server check", "delete ingress server --ignore-not-found", "delete networkpolicy address --ignore-not-found", closedAt, "delete pod server-0")
}

// Catches: an address that closes at an upgrade, as the server hasn't written its policy into every environment yet.
func TestUpWaitsForThePolicyOfTheServer(t *testing.T) {
	withStandIn(t)
	dir, calls := cluster(t)
	up(t, dir)
	was := len(calls())
	write(t, filepath.Join(dir, "ploceus"), "#!/bin/sh\necho \"ploceus $*\" >> '"+dir+"/calls'\n"+
		"case \"$1 $2\" in 'server check') [ -e '"+dir+"/looked' ] || { touch '"+dir+"/looked'; echo 'Namespace demo: has no NetworkPolicy ploceus-machine'; exit 1; };; esac\n")
	if out, err := run(dir, "local/up.sh"); err != nil || strings.Contains(out, "is closed now") {
		t.Errorf("%v %s", err, out)
	}
	isOpen(t, dir, true)
	inOrder(t, calls()[was:], "ploceus server check", "ploceus server check")
}

// Catches: an open address that stays open because what may be in its way can't be read at the last look, and a check
// that isn't asked then.
func TestUpClosesWhenWhatMayBeInTheWayCantBeRead(t *testing.T) {
	const inForce = `*'get configmap server-deploys'*) echo '{"data":{"PLOCEUS_MACHINE":"` + machineAt + `:18088"}}'; exit;;`
	for name, c := range map[string]struct {
		files            map[string]string
		answer, at, said string
		closed           string // what the stand-in's address is set to; "" for settings that stay
	}{
		"network.machine": {files: map[string]string{"looked": named}, answer: inForce,
			at: "get configmap server-deploys", said: "can't read the ConfigMap server-deploys", closed: "http://127.0.0.1:18091\n"},
		"the address itself": {at: "get ingress/server", said: "can't read whether the address of the server is open",
			closed: "http://127.0.0.1:18091\n"},
		"the secret of GitHub": {files: map[string]string{"settings": ofGitHub, "client-secret": "real"},
			at: "get secret ploceus-login", said: "can't read the Secret ploceus-login"},
	} {
		t.Run(name, func(t *testing.T) {
			if c.files["settings"] == "" {
				withStandIn(t)
			}
			dir, calls := cluster(t)
			for file, text := range c.files {
				write(t, filepath.Join(dir, file), text)
			}
			// From the publishing on, which is the last thing before the address is looked at.
			file := filepath.Join(dir, "bin/kubectl")
			write(t, file, strings.Replace(read(t, file), "f=${0%/*}/..\n",
				"f=${0%/*}/..\nif [ -e $f/published ]; then case \"$*\" in *'"+c.at+"'*-o\\ *) exit 1;; esac; fi\ncase \"$*\" in "+c.answer+" esac\n", 1))
			up(t, dir)
			if !present(dir, "ingress") || !present(dir, "policy-address") {
				t.Fatal("not open")
			}
			write(t, filepath.Join(dir, "local/publish-infra.sh"), "#!/bin/sh\ntouch '"+dir+"/published'\n")
			was := len(calls())
			out, err := run(dir, "local/up.sh")
			if err == nil || !strings.Contains(out, "is closed now") || !strings.Contains(out, c.said) ||
				c.closed != "" && read(t, filepath.Join(dir, "address-setting")) != c.closed ||
				present(dir, "ingress") || present(dir, "policy-address") || !strings.Contains(calls()[was:], "ploceus server check") {
				t.Errorf("%v %s", err, out)
			}
		})
	}
}

// Catches: an address that stays open, or a server that still answers at it, although Traefik doesn't say who asks, so
// that a pod passes for the browser; and a chart that gets the caBundle of a new certificate before the webhook has that
// certificate, or that Helm refuses for the note of a run that was killed.
func TestUpClosesWhenTraefikNoLongerSaysWhoAsks(t *testing.T) {
	for name, c := range map[string]struct {
		when       string
		unreadable bool // whether the address is open, once Traefik was asked
		renewed    bool // this checkout has no certificate of the webhook, so it makes another one
	}{
		"set back before the run":   {},
		"set back while it runs":    {when: "local/publish-infra.sh"},
		"the address can't be read": {unreadable: true},
		"from another checkout":     {renewed: true},
	} {
		t.Run(name, func(t *testing.T) {
			withStandIn(t)
			dir, calls := cluster(t)
			up(t, dir)
			when := c.when
			if c.unreadable { // from the second read on: the first is before anything changes
				file := filepath.Join(dir, "bin/kubectl")
				write(t, file, strings.Replace(read(t, file), "f=${0%/*}/..\n",
					"f=${0%/*}/..\ncase \"$*\" in *'get ingress/server'*) [ ! -e $f/address-read ] || exit 1; touch $f/address-read;; esac\n", 1))
			}
			if when == "" {
				write(t, filepath.Join(dir, "policy"), "Cluster")
			} else {
				write(t, filepath.Join(dir, when), "#!/bin/sh\necho Cluster > '"+dir+"/policy'\n")
			}
			write(t, filepath.Join(dir, "stubborn"), "")
			if c.renewed {
				otherCheckout(t, dir)
			}
			before := len(calls())
			out, err := run(dir, "local/up.sh")
			if err == nil || !strings.Contains(out, "doesn't keep externalTrafficPolicy Local") || !strings.Contains(out, "of the server is closed now") ||
				present(dir, "ingress") || present(dir, "policy-address") || read(t, filepath.Join(dir, "address-setting")) != "http://127.0.0.1:18091\n" {
				t.Errorf("%v %s", err, out)
			}
			_, after, _ := strings.Cut(calls()[before:], "delete networkpolicy address")
			inOrder(t, after, "delete secret -l owner=helm,name=ploceus,", "create secret tls webhook-tls", "upgrade --install ploceus", "delete pod server-0")
		})
	}
}

// otherCheckout takes away the certificate of the webhook, as in a checkout that didn't make the cluster.
func otherCheckout(t *testing.T, dir string) {
	t.Helper()
	for _, file := range []string{".state/tls.crt", ".state/tls.key"} {
		if err := os.Remove(filepath.Join(dir, file)); err != nil {
			t.Fatal(err)
		}
	}
}

// Catches: a webhook that gets a new certificate in a run that stops without the chart and its caBundle, so that the
// cluster refuses every new pod.
func TestUpWithoutAnUpgradeLeavesTheWebhook(t *testing.T) {
	for name, github := range map[string]bool{"a closed address": false, "an open one of GitHub": true} {
		t.Run(name, func(t *testing.T) {
			if !github {
				withStandIn(t)
			}
			dir, calls := cluster(t)
			if github {
				write(t, filepath.Join(dir, "settings"), ofGitHub)
				write(t, filepath.Join(dir, "client-secret"), "real")
			} else {
				inTheWay(t, dir, "Namespace demo: in the way")
			}
			up(t, dir)
			if present(dir, "ingress") != github {
				t.Fatalf("open: %v", !github)
			}
			otherCheckout(t, dir)
			write(t, filepath.Join(dir, "policy"), "Cluster")
			write(t, filepath.Join(dir, "stubborn"), "")
			before := len(calls())
			out, err := run(dir, "local/up.sh")
			if err == nil || !strings.Contains(out, "doesn't keep externalTrafficPolicy Local") || present(dir, "ingress") || present(dir, "policy-address") {
				t.Errorf("%v %s", err, out)
			}
			if after := calls()[before:]; strings.Contains(after, "webhook-tls") || strings.Contains(after, "upgrade --install ploceus") {
				t.Errorf("the webhook or the chart changed:\n%s", after)
			}
		})
	}
}

// Catches: an address that stays open although it gives no answer.
func TestUpClosesAnAddressThatDoesntAnswer(t *testing.T) {
	withStandIn(t)
	dir, calls := cluster(t)
	write(t, filepath.Join(dir, "mute"), "")
	out, err := run(dir, "local/up.sh")
	if err == nil || !strings.Contains(out, "didn't answer within a minute and is closed again") || strings.Contains(out, "The page of the server is at") {
		t.Errorf("%v %s", err, out)
	}
	isOpen(t, dir, false)
	if asked := strings.Count(calls(), "\ncurl "); asked < 2 {
		t.Errorf("asked %d times", asked)
	}
}

// Catches: a run that is stopped halfway through opening and leaves what the next one can't finish, or leaves a part of
// the address although something is in the way by then.
func TestUpStoppedWhileItOpensIsFinishedByTheNext(t *testing.T) {
	for name, line := range map[string]string{"nothing in the way": "", "something in the way": "Namespace demo: in the way"} {
		t.Run(name, func(t *testing.T) {
			withStandIn(t)
			dir, _ := cluster(t)
			// Killed between the policy and the Ingress.
			file := filepath.Join(dir, "bin/kubectl")
			write(t, file, strings.Replace(read(t, file), "f=${0%/*}/..\n",
				"f=${0%/*}/..\ncase \"$*\" in *'apply -f local/address.yaml') if [ ! -e $f/killed ]; then touch $f/killed $f/policy-address; kill -9 0; fi;; esac\n", 1))
			cmd := exec.Command(filepath.Join(dir, "local/up.sh"))
			cmd.Env = append(os.Environ(), "PATH="+filepath.Join(dir, "bin")+":"+os.Getenv("PATH"))
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if out, err := cmd.CombinedOutput(); err == nil || !present(dir, "policy-address") || present(dir, "ingress") {
				t.Fatalf("%v: %s", err, out)
			}
			if line != "" {
				inTheWay(t, dir, line)
			}
			out := up(t, dir)
			isOpen(t, dir, line == "")
			if strings.Contains(out, "stays closed") != (line != "") {
				t.Error(out)
			}
		})
	}
}

// Catches: the accounts of invitations left behind with their keys, or that of a person or of Kubernetes taken along.
func TestUpRemovesTheAccountsOfInvitations(t *testing.T) {
	dir, calls := cluster(t)
	file := filepath.Join(dir, "bin/kubectl")
	write(t, file, strings.Replace(read(t, file), "f=${0%/*}/..\n",
		"f=${0%/*}/..\ncase \"$*\" in *'get serviceaccounts -o name') printf 'serviceaccount/%s\\n' default bea person-0123456789abcdef0123 personal; exit;; esac\n", 1))
	out := up(t, dir)
	var removed []string
	for _, line := range strings.Split(calls(), "\n") {
		if account, ok := strings.CutPrefix(line, "kubectl -n ploceus-people delete serviceaccount/"); ok {
			removed = append(removed, account)
		}
	}
	if strings.Join(removed, " ") != "bea personal" || !strings.Contains(out, "removed the account bea of an invitation\n") || !strings.Contains(out, "removed the account personal of") {
		t.Error(removed, out)
	}
}

// Catches: an upgrade or a switch of sign-in that sets the other address than the one the server is reached at.
func TestTheSettingFollowsTheAddress(t *testing.T) {
	for name, c := range map[string]struct {
		parts []string
		want  string
	}{
		"open":   {[]string{"ingress", "policy-address"}, pageAt},
		"closed": {nil, closedAt},
		"half":   {[]string{"policy-address"}, closedAt},
	} {
		for script, args := range map[string][]string{"local/chart.sh": {"upgrade"}, "local/sign-in.sh": {"stand-in"}} {
			t.Run(name+" "+script, func(t *testing.T) {
				dir, calls := cluster(t)
				write(t, filepath.Join(dir, ".state/admin.yaml"), "")
				for _, file := range []string{"tls.crt", "builder/daemon.pem", "registry-ca.pem", "admin.toolbox.yaml"} {
					folders(t, dir, ".state/builder")
					write(t, filepath.Join(dir, ".state", file), "x")
				}
				write(t, filepath.Join(dir, ".state/image.json"), `{"containerimage.digest":"`+digest+`"}`)
				write(t, filepath.Join(dir, "local/login.yaml"), "")
				if script == "local/chart.sh" {
					write(t, filepath.Join(dir, "settings"), atStandIn)
				}
				for _, part := range c.parts {
					write(t, filepath.Join(dir, part), "")
				}
				out, err := run(dir, script, args...)
				if err != nil {
					t.Fatalf("%v: %s\n%s", err, out, calls())
				}
				if all := calls(); !strings.Contains(all, "--set-string "+c.want) || strings.Count(all, "login.address=") != 1 || strings.Contains(all, applied) {
					t.Errorf("%s", all)
				}
				if script == "local/sign-in.sh" && strings.Contains(out, "is open.") != (c.want == pageAt) {
					t.Error(out)
				}
			})
		}
	}
	t.Run("unreadable", func(t *testing.T) {
		dir, calls := cluster(t)
		for _, file := range []string{"tls.crt", "builder/daemon.pem", "registry-ca.pem", "admin.toolbox.yaml"} {
			folders(t, dir, ".state/builder")
			write(t, filepath.Join(dir, ".state", file), "x")
		}
		write(t, filepath.Join(dir, ".state/image.json"), `{"containerimage.digest":"`+digest+`"}`)
		write(t, filepath.Join(dir, "settings"), atStandIn)
		write(t, filepath.Join(dir, "unreadable"), "ingress/server")
		if out, err := run(dir, "local/chart.sh", "upgrade"); err == nil || !strings.Contains(out, "whether the address of the server is open") ||
			strings.Contains(calls(), "upgrade --install") {
			t.Errorf("%v %s", err, out)
		}
	})
}
