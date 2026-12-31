package jobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/ingresscontroller"
)

// What the chart names and the Jobs take from it, which "server secrets" asks about too.
const (
	SettingsMap   = ingresscontroller.SettingsMap // the ConfigMap with the settings of the deploys
	LoginSetting  = "PLOCEUS_REGISTRY_LOGIN_SECRET"
	BuilderSecret = "builder-client" // what a deploy shows the builder
	LoginKey      = ".dockerconfigjson"
	// BuilderAddress is where a deploy asks the builder, whose certificate has to be for this name.
	BuilderAddress = "tcp://buildkit.ploceus-system:1234"
)

// Settings are what the server has of its installation for its Jobs.
type Settings struct {
	Image   string // the platform image, which is this program
	Builder string // the image of the builder, whose buildctl asks it
	Aliases []any  // names that a pod has to be given, such as that of the local registry
	Login   string // the Secret with the login of the registry; empty for a registry without one
	Env     map[string]string
}

// Configured says whether this server has what its Jobs need.
func Configured() bool {
	return config.Env("PLOCEUS_JOB_IMAGE", "") != "" && config.Env("PLOCEUS_BUILDCTL_IMAGE", "") != ""
}

// FromEnv reads the settings of the server.
func FromEnv() (Settings, error) {
	s := Settings{Image: config.Env("PLOCEUS_JOB_IMAGE", ""), Builder: config.Env("PLOCEUS_BUILDCTL_IMAGE", ""),
		Login: config.Env(LoginSetting, ""), Env: map[string]string{}}
	if !Configured() {
		return s, errors.New("the server has no settings for deploys; a cluster admin installs Ploceus again with its chart, which makes the ConfigMap server-deploys, and restarts the server")
	}
	if raw := config.Env("PLOCEUS_HOST_ALIASES", ""); raw != "" {
		if err := json.Unmarshal([]byte(raw), &s.Aliases); err != nil {
			return s, fmt.Errorf("PLOCEUS_HOST_ALIASES: %w", err)
		}
	}
	for _, name := range []string{"PLOCEUS_REGISTRY", "PLOCEUS_PLAIN_HTTP", "PLOCEUS_REGISTRY_CA", "PLOCEUS_INFRA_CHART", "PLOCEUS_DOMAIN"} {
		if v := config.Env(name, ""); v != "" {
			s.Env[name] = v
		}
	}
	return s, nil
}

// Where the containers of a Job find things. The token is not where programs look by themselves: none picks up the
// namespace of the builds.
const (
	sourceDir  = "/source"
	stateDir   = "/state"
	tokenDir   = "/var/run/ploceus"
	builderDir = "/builder"
	toolsDir   = "/tools"
	configDir  = "/etc/ploceus-config"
	loginDir   = "/registry-login"
	kubeconfig = "/tmp/kubeconfig"
)

type object = map[string]any

func mount(name, at string) object { return object{"name": name, "mountPath": at} }
func readOnly(name, at string) object {
	return object{"name": name, "mountPath": at, "readOnly": true}
}

func container(name, image string, args []string, env []any, mounts ...object) object {
	c := object{"name": name, "image": image, "args": args, "volumeMounts": mounts,
		"securityContext": object{"allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true, "capabilities": object{"drop": []string{"ALL"}}},
		"resources": object{"requests": object{"memory": "128Mi", "ephemeral-storage": "128Mi"},
			"limits": object{"memory": "1Gi", "ephemeral-storage": "1Gi"}}}
	if len(env) > 0 {
		c["env"] = env
	}
	return c
}

// withLogin gives a container the login of the registry. Only for one in which no command of a repository runs.
func (s Settings) withLogin(c object) object {
	if s.Login == "" {
		return c
	}
	env, _ := c["env"].([]any)
	c["env"] = append(slices.Clone(env), object{"name": "PLOCEUS_REGISTRY_LOGIN", "value": path.Join(loginDir, "config.json")})
	mounts, _ := c["volumeMounts"].([]object)
	c["volumeMounts"] = append(mounts, readOnly("registry-login", loginDir))
	return c
}

// whose gives the labels of the Job of a request and the account that it runs as.
func (r Request) whose(uid string) (labels map[string]string, account string) {
	if r.Kind == Shared {
		return map[string]string{keyLabel: sharedKey}, sharedAccount
	}
	return map[string]string{keyLabel: key(uid, r.Repo), envLabel: r.NS, uidLabel: uid}, accountName(r.NS, uid)
}

// alone is what the one container of a Job runs that fetches and builds nothing.
func (r Request) alone() []string {
	if r.Kind == Shared {
		return []string{"job", Shared, r.Ref}
	}
	args := []string{"job", "destroy", r.NS, r.Repo}
	if r.seen != "" {
		args = append(args, r.seen)
	}
	return args
}

// Spec is the Job of a request. Every container has only its own keys: fetch that of the repository, build that of the
// builder, deploy none but the token of one environment, or of the shared infra. It is made suspended; tend releases it.
func Spec(name string, r Request, uid, started string, s Settings) object {
	labels, account := r.whose(uid)
	env := []any{}
	for _, v := range [][2]string{{"HOME", "/tmp"}, {"PLOCEUS_KUBECONFIG", kubeconfig}, {"PLOCEUS_CONFIG", path.Join(configDir, "config.yaml")}, {"PLOCEUS_JOB", name}} {
		env = append(env, object{"name": v[0], "value": v[1]})
	}
	for _, key := range slices.Sorted(maps.Keys(s.Env)) {
		env = append(env, object{"name": key, "value": s.Env[key]})
	}
	env = append(env, object{"name": "PLOCEUS_POD", "valueFrom": object{"fieldRef": object{"fieldPath": "metadata.name"}}})
	environment, settings := readOnly("environment", tokenDir), readOnly("config", configDir)
	volumes := []object{
		{"name": "environment", "projected": object{"defaultMode": 0o440, "sources": []any{
			object{"serviceAccountToken": object{"path": "token", "expirationSeconds": 3600}},
			object{"configMap": object{"name": "kube-root-ca.crt", "items": []any{object{"key": "ca.crt", "path": "ca.crt"}}}},
		}}},
		{"name": "config", "configMap": object{"name": "ploceus-config"}},
	}
	empty := func(names ...string) {
		for _, n := range names {
			volumes = append(volumes, object{"name": n, "emptyDir": object{}})
		}
	}
	var before []object
	var last object
	if r.Kind != Deploy {
		// A removal and the shared infra run kubectl and Helm, and read the infra chart for that.
		last = s.withLogin(container("deploy", s.Image, r.alone(), env, environment, settings, mount("tmp-deploy", "/tmp")))
		empty("tmp-deploy")
	} else {
		fetch := []string{"fetch"}
		if r.Entry.Insecure {
			fetch = append(fetch, "--insecure")
		}
		fetch = append(fetch, r.Repo, r.Entry.Repository, r.Ref)
		fetchMounts := []object{mount("source", sourceDir), mount("git", "/git"), mount("tmp-fetch", "/tmp")}
		if r.Entry.Credential != "" {
			fetchMounts = append(fetchMounts, readOnly("credential", "/credential"))
			// Optional, so that a name without a Secret fails at once, with a reason, and doesn't wait for an hour.
			volumes = append(volumes, object{"name": "credential", "secret": object{"secretName": r.Entry.Credential, "defaultMode": 0o440, "optional": true}})
		}
		tools := container("tools", s.Builder, nil, nil, mount("tools", toolsDir))
		delete(tools, "args")
		tools["command"] = []string{"cp", "/usr/bin/buildctl", path.Join(toolsDir, "buildctl")}
		build := append([]any{}, env...)
		for _, v := range [][2]string{{"PLOCEUS_BUILDCTL", path.Join(toolsDir, "buildctl")}, {"PLOCEUS_BUILDER_CERTS", builderDir},
			// Exactly this: the certificate of the builder has no other name for it.
			{"PLOCEUS_BUILDKIT", BuilderAddress}} {
			build = append(build, object{"name": v[0], "value": v[1]})
		}
		before = []object{
			container("fetch", s.Image, fetch, nil, fetchMounts...),
			tools,
			s.withLogin(container("build", s.Image, []string{"job", "prepare", r.NS, r.Repo, r.Ref}, build, environment, readOnly("builder", builderDir),
				settings, readOnly("source", sourceDir), mount("state", stateDir), readOnly("tools", toolsDir), mount("tmp-build", "/tmp"))),
		}
		last = container("deploy", s.Image, []string{"job", "apply", r.NS, r.Repo}, env, environment, settings, readOnly("source", sourceDir),
			readOnly("state", stateDir), mount("work", "/work"), mount("tmp-deploy", "/tmp"))
		volumes = append(volumes, object{"name": "builder", "secret": object{"secretName": BuilderSecret, "defaultMode": 0o440}})
		empty("source", "git", "state", "tools", "work", "tmp-fetch", "tmp-build", "tmp-deploy")
	}
	if s.Login != "" {
		volumes = append(volumes, object{"name": "registry-login", "secret": object{"secretName": s.Login, "defaultMode": 0o440,
			"items": []any{object{"key": LoginKey, "path": "config.json"}}}})
	}
	pod := object{
		"serviceAccountName": account, "automountServiceAccountToken": false, "enableServiceLinks": false,
		"restartPolicy": "Never", "terminationGracePeriodSeconds": 60,
		"securityContext": object{"runAsNonRoot": true, "runAsUser": 65534, "runAsGroup": 65534, "fsGroup": 65534,
			"seccompProfile": object{"type": "RuntimeDefault"}},
		"containers": []object{last}, "volumes": volumes,
	}
	if before != nil {
		pod["initContainers"] = before
	}
	if len(s.Aliases) > 0 {
		pod["hostAliases"] = s.Aliases
	}
	return object{"apiVersion": "batch/v1", "kind": "Job",
		"metadata": object{"name": name, "namespace": Namespace, "labels": labels, "annotations": map[string]string{
			repoNote: r.Repo, refNote: r.Ref, kindNote: r.Kind, byNote: r.By, startedNote: started, entryNote: r.claimed}},
		"spec": object{"suspend": true, "backoffLimit": 0, "podReplacementPolicy": "Failed", "activeDeadlineSeconds": 3600,
			"ttlSecondsAfterFinished": 604800, "template": object{"metadata": object{"labels": labels}, "spec": pod}}}
}
