package deploy

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/stop"
)

// offers is a chart that lets jaeger and mocks be shared; redis is of each environment.
const offers = `version: 1.4.0
annotations: {ploceus.dev/shared: "jaeger=jaeger mocks=mocks,mocks-admin"}
dependencies: [{name: jaeger, condition: jaeger.enabled}, {name: mocks, condition: "mocks.enabled,global.mocks"}, {name: redis, condition: redis.enabled}]
`

// sharing is a fake cluster whose helm shows that chart, answers "get values" from the file "values" and notes what it
// rolls out. The chart of 1.3.0 also had a part "gone".
func sharing(t *testing.T) (f fake) {
	t.Helper()
	f = fakeCluster(t)
	config.Current = config.Config{InfraChart: "oci://x/infra"}
	f.write(t, "chart", offers)
	f.write(t, "values", "null\n")
	f.script(t, "helm", `case "$*" in
*"show chart"*--version\ 1.3.0*) printf 'version: 1.3.0\ndependencies: [{name: gone, condition: gone.enabled}]\n';;
*"show chart"*) cat "`+f.path("chart")+`";;
*"get values"*) [ ! -e "`+f.path("no-release")+`" ] || { echo "Error: release: not found" >&2; exit 1; }
  [ ! -e "`+f.path("unreadable")+`" ] || { echo "Error: hunter22" >&2; exit 1; }
  cat "`+f.path("values")+`";;
*upgrade*) echo "$*" >> "`+f.path("upgrades")+`"; touch "`+f.path("upgrading")+`"; [ ! -e "`+f.path("slow")+`" ] || sleep 2;;
esac`)
	// The pod of a Job: its own kubeconfig, and helm itself.
	f.write(t, "kubeconfig", "")
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv(kube.PodKubeconfig, f.path("kubeconfig"))
	return f
}

func sharedJob(version string) (said, why string, err error) {
	var out, ended bytes.Buffer
	err = SharedJob(&out, &ended, version)
	return out.String(), ended.String(), err
}

// Catches: another version than was asked for, a part of an environment run centrally or a shared one left out, another
// namespace, and no record, or one of other services, so that environments keep running their own.
func TestASharedInstallWritesDownWhatRuns(t *testing.T) {
	f := sharing(t)
	said, why, err := sharedJob("1.4.0")
	if err != nil || why != "" || !strings.Contains(said, "shared infra 1.4.0: jaeger, mocks\n") || !strings.Contains(said, " Done\n") {
		t.Fatalf("%v %q\n%s", err, why, said)
	}
	upgrade := f.read("upgrades")
	for _, part := range []string{"--namespace ploceus-shared ", "--version 1.4.0 ", "jaeger.enabled=true", "redis.enabled=false"} {
		if !strings.Contains(upgrade, part) {
			t.Errorf("no %q in %s", part, upgrade)
		}
	}
	record, _ := f.load(sharedState)
	if record.Data["version"] != "1.4.0" || record.Data["components"] != `{"jaeger":["jaeger"],"mocks":["mocks","mocks-admin"]}` {
		t.Errorf("%v", record.Data)
	}
	version, components, err := SharedRecord(f.k)
	if err != nil || version != "1.4.0" || strings.Join(components, " ") != "jaeger mocks" {
		t.Errorf("%s %v %v", version, components, err)
	}
}

// Catches: a chart that shares nothing installed as if it did, and a part that needs one which each environment runs.
func TestAChartThatCantBeSharedIsNotRolledOut(t *testing.T) {
	for says, chart := range map[string]string{
		"marks nothing as shareable": strings.Replace(offers, "ploceus.dev/shared:", "other:", 1),
		`"redis" is needed by`:       strings.Replace(offers, "annotations: {", `annotations: {ploceus.dev/requires: "jaeger=redis", `, 1),
	} {
		f := sharing(t)
		f.write(t, "chart", chart)
		_, why, err := sharedJob("")
		if err == nil || !strings.Contains(err.Error(), says) || !strings.Contains(why, says) || f.flagged("upgrades") {
			t.Errorf("%v %q %s", err, why, f.read("upgrades"))
		}
	}
}

// Catches: a record that can't be read told as nothing installed, or one without components as broken.
func TestTheRecordOfTheSharedInfra(t *testing.T) {
	f := sharing(t)
	if version, components, err := SharedRecord(f.k); err != nil || version != "" || components == nil {
		t.Errorf("nothing installed: %q %v %v", version, components, err)
	}
	f.put(sharedState, "version", "1.3.0")
	if version, components, err := SharedRecord(f.k); err != nil || version != "1.3.0" || len(components) != 0 {
		t.Errorf("%s %v %v", version, components, err)
	}
	f.put(sharedState, "components", "hand-made")
	if _, _, err := SharedRecord(f.k); err == nil || err.Error() != "the record of the shared infra can't be read" {
		t.Error(err)
	}
}

// Catches: values of a cluster admin put back to the defaults without a word, a refusal that shows them, switches alone
// taken for values of their own, and a release that can't be read taken for one without values.
func TestValuesOfAClusterAdminAreKept(t *testing.T) {
	const own, unread = "installed with values of its own; a cluster admin upgrades it with ploceus shared install", "can't be read, so nothing was changed"
	for name, c := range map[string]struct {
		values, flag, says string
	}{
		"none":                  {values: "null"},
		"switches only":         {values: `{"jaeger":{"enabled":true},"redis":{"enabled":false},"global":{"mocks":true}}`},
		"no release yet":        {flag: "no-release"},
		"a value beside":        {values: `{"jaeger":{"enabled":true,"password":"hunter22"}}`, says: own},
		"a value at the top":    {values: `{"hunter22":1}`, says: own},
		"a part set to nothing": {values: `{"mocks":{"image":null}}`, says: own},
		"can't be asked":        {flag: "unreadable", says: unread},
		"can't be understood":   {values: `hunter22`, says: unread},
	} {
		t.Run(name, func(t *testing.T) {
			f := sharing(t)
			f.write(t, "values", c.values)
			if c.flag != "" {
				f.flag(c.flag)
			}
			said, why, err := sharedJob("")
			if c.says == "" {
				if err != nil || !f.flagged("upgrades") {
					t.Fatal(err, said)
				}
				return
			}
			if err == nil || !strings.Contains(why, c.says) || f.flagged("upgrades") || f.flagged("cm-"+sharedState) {
				t.Errorf("%v %q", err, why)
			}
			if all := said + why + err.Error(); strings.Contains(all, "hunter22") {
				t.Error("shown:", all)
			}
		})
	}
}

// Catches: a part that the new version no longer has taken for a value of its own, so that no upgrade ever goes on.
func TestASwitchOfTheInstalledVersionIsNoValue(t *testing.T) {
	for installed, goesOn := range map[string]bool{"1.3.0": true, "": false} {
		f := sharing(t)
		f.put(sharedState, "version", installed)
		f.write(t, "values", `{"gone":{"enabled":false}}`)
		_, why, err := sharedJob("")
		if (err == nil) != goesOn || f.flagged("upgrades") != goesOn {
			t.Errorf("%q: %v %q", installed, err, why)
		}
	}
}

// Catches: an argument of Helm that the version of a request chooses, and the page told nothing about why.
func TestAVersionThatIsNoneIsNotHandedToHelm(t *testing.T) {
	for _, version := range []string{"-h", "--set", "1.4.0;x", "$(x)", strings.Repeat("1", 101)} {
		f := sharing(t)
		f.script(t, "helm", `touch "`+f.path("helm-ran")+`"`)
		_, why, err := sharedJob(version)
		if err == nil || !strings.Contains(why, "invalid version") || f.flagged("helm-ran") {
			t.Errorf("%s: %v %q", version, err, why)
		}
	}
	for _, version := range []string{"", "1.4.0", "1.4.0-rc1", ">=1.2 <2 || 3.x", strings.Repeat("1", 100)} {
		if err := CheckVersion(version); err != nil {
			t.Errorf("%s: %v", version, err)
		}
	}
}

// Catches: "ploceus shared install --version -h", which fails later with an unclear error instead of a refusal.
func TestSharedInstallRefusesAVersionWithADashInFront(t *testing.T) {
	f := sharing(t)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("PLOCEUS_HOME", t.TempDir())
	var said bytes.Buffer
	// Refused at once: there is no key of an admin yet.
	if err := InstallShared(&said, "-h"); err == nil || !strings.Contains(err.Error(), "invalid version") {
		t.Errorf("without a key: %v", err)
	}
	// A laptop runs Helm in a container.
	f.script(t, "docker", `case "$*" in *"show chart"*) cat "`+f.path("chart")+`";; *upgrade*) touch "`+f.path("upgrades")+`";; esac`)
	if err := os.WriteFile(config.Home()+"/admin.yaml", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"-h", "-1.4.0"} {
		if err := InstallShared(&said, version); err == nil || !strings.Contains(err.Error(), "invalid version") || f.flagged("upgrades") {
			t.Errorf("%s: %v", version, err)
		}
	}
	for _, version := range []string{"1.4.0-rc1", ">=1.2 <2 || 3.x"} {
		if err := InstallShared(&said, version); err != nil || !f.flagged("upgrades") {
			t.Errorf("%s: %v", version, err)
		}
	}
}

// Catches: a cancel before Helm that rolls out all the same, and one while Helm works that leaves a release which the
// record says nothing of.
func TestACancelOfASharedInstall(t *testing.T) {
	t.Run("before Helm", func(t *testing.T) {
		f := sharing(t)
		asked := stops(t)
		f.script(t, "helm", `case "$*" in *"show chart"*) cat "`+f.path("chart")+`";; *"get values"*) touch "`+f.path("asking")+`"; sleep 1; echo null;; *upgrade*) touch "`+f.path("upgrading")+`";; esac`)
		cancelAt(t, f, "asking", asked)
		_, why, err := sharedJob("")
		if !errors.Is(err, stop.ErrStopped) || why != StoppedEarly || f.flagged("upgrading") || f.flagged("cm-"+sharedState) {
			t.Errorf("%v %q", err, why)
		}
	})
	t.Run("after the values were read", func(t *testing.T) {
		f := sharing(t)
		asked := stops(t)
		f.put(sharedState, "version", "1.3.0")
		f.script(t, "helm", `case "$*" in *"show chart"*--version\ 1.3.0*) touch "`+f.path("asking")+`"; sleep 1; printf 'version: 1.3.0\ndependencies: [{name: gone, condition: gone.enabled}]\n';; *"show chart"*) cat "`+f.path("chart")+`";; *"get values"*) echo '{"gone":{"enabled":true}}';; *upgrade*) touch "`+f.path("upgrading")+`";; esac`)
		cancelAt(t, f, "asking", asked)
		_, why, err := sharedJob("")
		if !errors.Is(err, stop.ErrStopped) || why != StoppedEarly || f.flagged("upgrading") {
			t.Errorf("%v %q", err, why)
		}
	})
	t.Run("while Helm works", func(t *testing.T) {
		f := sharing(t)
		asked := stops(t)
		soon(t)
		f.flag("slow")
		cancelAt(t, f, "upgrading", asked)
		_, why, err := sharedJob("")
		record, _ := f.load(sharedState)
		if err != nil || why != "" || record.Data["version"] != "1.4.0" {
			t.Errorf("%v %q %v", err, why, record.Data)
		}
	})
}

// Catches: "ploceus shared install" with another key than that of the cluster, or held up by the values that whoever
// runs it has: those are applied again.
func TestSharedInstallOfAClusterAdmin(t *testing.T) {
	f := sharing(t)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("PLOCEUS_HOME", t.TempDir())
	// A laptop runs Helm in a container.
	f.script(t, "docker", `case "$*" in *"show chart"*) cat "`+f.path("chart")+`";; *"get values"*) touch "`+f.path("values-asked")+`"; cat "`+f.path("values")+`";; *upgrade*) echo "$*" >> "`+f.path("upgrades")+`";; esac`)
	var said bytes.Buffer
	if err := InstallShared(&said, ""); err == nil || !strings.Contains(err.Error(), `no credentials for "admin"`) || f.flagged("upgrades") {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.Home()+"/admin.yaml", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.write(t, "own-values", "jaeger: {password: x}\n")
	config.Current.InfraValues = f.path("own-values")
	f.write(t, "values", `{"jaeger":{"password":"x"}}`)
	if err := InstallShared(&said, ""); err != nil || !strings.Contains(f.read("upgrades"), "-f ") || f.flagged("values-asked") {
		t.Fatal(err, said.String(), f.read("upgrades"))
	}
}
