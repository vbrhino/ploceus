package jobs

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

type specContainer struct {
	Name            string
	Args            []string
	SecurityContext struct {
		AllowPrivilegeEscalation, ReadOnlyRootFilesystem *bool
		Capabilities                                     struct{ Drop []string }
		Privileged                                       bool
		RunAsUser                                        *int
	}
	VolumeMounts []struct {
		Name, MountPath string
		ReadOnly        bool
	}
	Env []struct{ Name, Value string }
}

type spec struct {
	Spec struct {
		Suspend                             bool
		BackoffLimit, ActiveDeadlineSeconds *int
		TTLSecondsAfterFinished             *int
		Template                            struct {
			Spec struct {
				ServiceAccountName           string
				AutomountServiceAccountToken *bool
				EnableServiceLinks           *bool
				ShareProcessNamespace        *bool
				HostNetwork, HostPID         bool
				RestartPolicy                string
				SecurityContext              struct {
					RunAsNonRoot   bool
					RunAsUser      int
					SeccompProfile struct{ Type string }
				}
				InitContainers, Containers []specContainer
				Volumes                    []map[string]any
				HostAliases                []any
			}
		}
	}
}

func specOf(t *testing.T, r Request) (spec, string) {
	t.Helper()
	r.Entry.Credential = "git-shop"
	raw, err := json.Marshal(Spec("d1-1", r, newUID, "2030-01-01T00:00:00Z", settings))
	if err != nil {
		t.Fatal(err)
	}
	var s spec
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s, string(raw)
}

// Catches: a key, the token or a folder handed to a container that has no use for it: this is the border between the
// repository's commands and the keys. "ro" is mounted read only.
func TestEveryContainerHasOnlyItsOwnMounts(t *testing.T) {
	destroy := asked
	destroy.Kind = Destroy
	for kind, c := range map[string]struct {
		r    Request
		want []string
	}{
		"deploy": {asked, []string{
			"fetch: source=/source git=/git tmp-fetch=/tmp credential=/credential:ro",
			"tools: tools=/tools",
			"build: environment=/var/run/ploceus:ro builder=/builder:ro config=/etc/ploceus-config:ro source=/source:ro state=/state tools=/tools:ro tmp-build=/tmp registry-login=/registry-login:ro",
			"deploy: environment=/var/run/ploceus:ro config=/etc/ploceus-config:ro source=/source:ro state=/state:ro work=/work tmp-deploy=/tmp",
		}},
		"destroy": {destroy, []string{"deploy: environment=/var/run/ploceus:ro config=/etc/ploceus-config:ro tmp-deploy=/tmp registry-login=/registry-login:ro"}},
	} {
		s, _ := specOf(t, c.r)
		pod := s.Spec.Template.Spec
		var got []string
		for _, container := range append(pod.InitContainers, pod.Containers...) {
			line := container.Name + ":"
			for _, m := range container.VolumeMounts {
				line += " " + m.Name + "=" + m.MountPath
				if m.ReadOnly {
					line += ":ro"
				}
			}
			got = append(got, line)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n%s", kind, strings.Join(got, "\n"))
		}
	}
}

// Catches: a container with the login that isn't told where it is, one beside the repository's commands that is told,
// and a registry without a login for which the pod waits for a Secret with no name.
func TestOnlyBuildAndRemovalHaveTheRegistryLogin(t *testing.T) {
	destroy := asked
	destroy.Kind = Destroy
	for container, r := range map[string]Request{"build": asked, "deploy": destroy} {
		s, _ := specOf(t, r)
		pod := s.Spec.Template.Spec
		var told []string
		for _, c := range append(pod.InitContainers, pod.Containers...) {
			for _, e := range c.Env {
				if e.Name == "PLOCEUS_REGISTRY_LOGIN" {
					told = append(told, c.Name+" "+e.Value)
				}
			}
		}
		if want := []string{container + " /registry-login/config.json"}; !reflect.DeepEqual(told, want) {
			t.Errorf("%s: %v", r.Kind, told)
		}
	}
	without := settings
	without.Login = ""
	raw, err := json.Marshal(Spec("d1-1", asked, newUID, "2030-01-01T00:00:00Z", without))
	if err != nil || strings.Contains(strings.ToLower(string(raw)), "login") {
		t.Errorf("%v %s", err, raw)
	}
}

// Catches: a server that doesn't pass the Secret of the login on to its Jobs.
func TestTheServerNamesTheSecretOfTheLogin(t *testing.T) {
	t.Setenv("PLOCEUS_JOB_IMAGE", "image")
	t.Setenv("PLOCEUS_BUILDCTL_IMAGE", "buildkit")
	t.Setenv("PLOCEUS_REGISTRY_LOGIN_SECRET", "of-the-registry")
	if s, err := FromEnv(); err != nil || s.Login != "of-the-registry" {
		t.Errorf("%q %v", s.Login, err)
	}
}

// Catches: a server that knows the authority of its registry and whose Jobs don't.
func TestTheServerPassesTheAuthorityOfTheRegistryOn(t *testing.T) {
	t.Setenv("PLOCEUS_JOB_IMAGE", "image")
	t.Setenv("PLOCEUS_BUILDCTL_IMAGE", "buildkit")
	t.Setenv("PLOCEUS_REGISTRY_CA", "/etc/ploceus-config/registry-ca.pem")
	if s, err := FromEnv(); err != nil || s.Env["PLOCEUS_REGISTRY_CA"] != "/etc/ploceus-config/registry-ca.pem" {
		t.Errorf("%v %v", s.Env, err)
	}
}

// Catches: a pod that Pod Security "restricted" refuses, or one that lets something through: the token of an account by
// itself, something of the node, processes that see each other.
func TestTheJobHasRestrictedPods(t *testing.T) {
	s, raw := specOf(t, asked)
	pod := s.Spec.Template.Spec
	no := func(b *bool) bool { return b != nil && !*b }
	if pod.ServiceAccountName != "env-demo-22222222" || !no(pod.AutomountServiceAccountToken) || !no(pod.EnableServiceLinks) || pod.ShareProcessNamespace != nil ||
		pod.HostNetwork || pod.HostPID || !pod.SecurityContext.RunAsNonRoot || pod.SecurityContext.RunAsUser == 0 || pod.SecurityContext.SeccompProfile.Type != "RuntimeDefault" ||
		strings.Contains(raw, "hostPath") || pod.HostAliases != nil {
		t.Errorf("%s", raw)
	}
	for _, c := range append(pod.InitContainers, pod.Containers...) {
		sc := c.SecurityContext
		if !no(sc.AllowPrivilegeEscalation) || sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem || sc.Privileged || sc.RunAsUser != nil ||
			!reflect.DeepEqual(sc.Capabilities.Drop, []string{"ALL"}) {
			t.Errorf("%s: %+v", c.Name, sc)
		}
	}
}

// Catches: a Job that runs for ever and holds its repository, one that runs a deploy twice by itself, one that stays, and
// one that starts before tend says so.
func TestAJobAlwaysEnds(t *testing.T) {
	s, raw := specOf(t, asked)
	if j := s.Spec; j.BackoffLimit == nil || *j.BackoffLimit != 0 || j.Template.Spec.RestartPolicy != "Never" ||
		j.ActiveDeadlineSeconds == nil || *j.ActiveDeadlineSeconds != 3600 || j.TTLSecondsAfterFinished == nil || !j.Suspend {
		t.Errorf("%s", raw)
	}
}

// Catches: a volume that holds something else than its name says, such as the key of the builder as the settings, or a
// Secret that reaches a container through its environment.
func TestTheVolumesHoldWhatTheirNamesSay(t *testing.T) {
	s, raw := specOf(t, asked)
	got := map[string]string{}
	for _, v := range s.Spec.Template.Spec.Volumes {
		name, _ := v["name"].(string)
		delete(v, "name")
		source, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		got[name] = string(source)
	}
	want := map[string]string{
		"builder":        `{"secret":{"defaultMode":288,"secretName":"builder-client"}}`,
		"config":         `{"configMap":{"name":"ploceus-config"}}`,
		"credential":     `{"secret":{"defaultMode":288,"optional":true,"secretName":"git-shop"}}`,
		"registry-login": `{"secret":{"defaultMode":288,"items":[{"key":".dockerconfigjson","path":"config.json"}],"secretName":"registry-login"}}`,
		"environment": `{"projected":{"defaultMode":288,"sources":[{"serviceAccountToken":{"expirationSeconds":3600,"path":"token"}},` +
			`{"configMap":{"items":[{"key":"ca.crt","path":"ca.crt"}],"name":"kube-root-ca.crt"}}]}}`,
	}
	for _, name := range []string{"source", "git", "state", "tools", "work", "tmp-fetch", "tmp-build", "tmp-deploy"} {
		want[name] = `{"emptyDir":{}}`
	}
	if !reflect.DeepEqual(got, want) || strings.Contains(raw, "secretKeyRef") || strings.Contains(raw, "envFrom") {
		t.Errorf("%v\n%s", got, raw)
	}
}

// Catches: a server without settings that starts Jobs with no image, or whose admin isn't told what makes the settings and
// that the server reads them only when it starts.
func TestWithoutSettingsNoDeploysStart(t *testing.T) {
	t.Setenv("PLOCEUS_JOB_IMAGE", "image")
	t.Setenv("PLOCEUS_BUILDCTL_IMAGE", "")
	if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "with its chart, which makes the ConfigMap server-deploys, and restarts the server") {
		t.Errorf("err %v", err)
	}
}
