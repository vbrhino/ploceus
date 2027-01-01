package offload

// The Job of a run: one pod. "prepare" puts this program on a volume, so that "run", an image of the developer, can
// run it, and "io" takes the source and gives the output.

import (
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// ToolsDir is where the containers of a run have the program of Ploceus.
const ToolsDir = "/tools"

const (
	program   = ToolsDir + "/ploceus"
	ioUser    = 65534
	cpuAsked  = "100m"
	keepEnded = 7 * 24 * time.Hour
	// what a run has beside the command: ioTotal for the source to come, and the time after its end
	beside = 3*time.Hour + 40*time.Minute
)

type object = map[string]any

// jobOf is the Job of a run. name is that of the Job, short that of the repository, image that of Ploceus, claim the
// volume of the repository, empty where the cluster keeps none, and start tells this call from another.
func jobOf(s Settings, name, short, image, claim, start string) object {
	labels := map[string]string{kube.RunLabel: short}
	cpu := cpuAsked
	if kube.Quantity(s.CPU) < kube.Quantity(cpuAsked) {
		cpu = s.CPU // a request above the limit is refused
	}
	command := []string{"offload", "run", "--dir=" + literal(s.Dir), "--timeout=" + s.Timeout.String()}
	for _, report := range s.Reports {
		command = append(command, "--report="+literal(report))
	}
	command = append(command, "--")
	for _, arg := range s.Command {
		command = append(command, literal(arg))
	}
	own := func(name, verb string, mounts ...object) object {
		return object{"name": name, "image": image, "args": []string{"offload", verb}, "volumeMounts": mounts,
			"resources": object{"requests": object{"memory": "32Mi"}, "limits": object{"memory": "256Mi"}},
			"securityContext": object{"allowPrivilegeEscalation": false, "runAsUser": ioUser, "runAsNonRoot": true,
				"readOnlyRootFilesystem": true, "capabilities": object{"drop": []string{"ALL"}}}}
	}
	prepare := own("prepare", "prepare", mount("tools", ToolsDir))
	chunks := chunkVolume(claim)
	fsGroup := object{"fsGroup": ioUser, "seccompProfile": object{"type": "RuntimeDefault"}}
	if claim != "" {
		args := []string{"offload", "prepare", "--volume=" + cacheDir}
		for _, path := range s.Cache {
			args = append(args, "--keep="+cacheName(path))
		}
		prepare["args"] = args
		prepare["volumeMounts"] = []object{mount("tools", ToolsDir), mount("cache", cacheDir)}
		// Its error is what a person reads: without this there is only an exit code.
		prepare["terminationMessagePolicy"] = "FallbackToLogsOnError"
		fsGroup["fsGroupChangePolicy"] = "OnRootMismatch" // or every start walks over all files
	}
	run := object{"name": kube.RunContainer, "image": s.Image, "command": []string{program}, "args": command,
		"resources": object{"requests": object{"memory": s.Memory, "cpu": cpu}, "limits": object{"memory": s.Memory, "cpu": s.CPU}},
		"envFrom":   []object{{"secretRef": object{"name": "ploceus-variables", "optional": true}}},
		"securityContext": object{"allowPrivilegeEscalation": false,
			"capabilities": object{"drop": []string{"NET_RAW"}}},
		"volumeMounts": []object{readOnly("tools", ToolsDir), chunks.mount(true), readOnly("ctl", InPod.Ctl),
			mount("work", InPod.Work), mount("out", InPod.Out)}}
	if claim != "" {
		for _, path := range s.Cache {
			// Not literal: Kubernetes reads no variables in the path of a mount.
			run["volumeMounts"] = append(run["volumeMounts"].([]object),
				object{"name": "cache", "mountPath": path, "subPath": "paths/" + cacheName(path)})
		}
	}
	pod := object{
		"restartPolicy": "Never", "automountServiceAccountToken": false, "enableServiceLinks": false,
		"terminationGracePeriodSeconds": int((stopGrace + 15*time.Second).Seconds()),
		"securityContext":               fsGroup,
		"initContainers":                []object{prepare},
		// "run" first: "io" counts its idle time from its own start, so the image of "run" is there by then.
		"containers": []object{run, own("io", "io", chunks.mount(false), mount("ctl", InPod.Ctl), readOnly("out", InPod.Out))},
		"volumes": []object{volume("tools", ""), chunks.volume, volume("ctl", ""), volume("work", "10Gi"),
			volume("out", "2Gi")},
	}
	annotations := map[string]string{
		kube.RunCommandKey: kube.OneLine(strings.Join(s.Command, " "), 1000), kube.RunByKey: kube.OneLine(s.Who, 200),
		kube.RunRepoKey: s.Repo, kube.RunStartKey: start}
	if s.Agent {
		annotations[kube.RunAgentKey] = "true"
	}
	return object{"apiVersion": "batch/v1", "kind": "Job",
		"metadata": object{"name": name, "labels": labels, "annotations": annotations},
		"spec": object{"suspend": true, "backoffLimit": 0, "ttlSecondsAfterFinished": int(keepEnded.Seconds()),
			"activeDeadlineSeconds": int((beside + s.Timeout).Seconds()),
			"template":              object{"metadata": object{"labels": labels}, "spec": pod}}}
}

// cacheDir is where "prepare" has the volume of the repository.
const cacheDir = "/cache"

// cacheName is the folder in paths/ of the volume that holds the cache of a path.
func cacheName(path string) string { return sum([]byte(path))[:12] }

// chunkStore is where the chunks of the working copy are kept: a folder of the volume of the repository, or else a
// volume of the pod's own. Outside "prepare", only "chunks" and the caches that a run asks for are seen of the volume.
type chunkStore struct {
	volume object
	at     object // what its mounts have beside the path
}

func chunkVolume(claim string) chunkStore {
	if claim == "" {
		return chunkStore{volume: volume("chunks", "1Gi"), at: object{"name": "chunks"}}
	}
	return chunkStore{volume: object{"name": "cache", "persistentVolumeClaim": object{"claimName": claim}},
		at: object{"name": "cache", "subPath": "chunks"}}
}

func (c chunkStore) mount(readonly bool) object {
	m := maps.Clone(c.at)
	m["mountPath"] = InPod.Chunks
	if readonly {
		m["readOnly"] = true
	}
	return m
}

// literal keeps Kubernetes from reading "$(NAME)" in a command as a variable.
func literal(s string) string { return strings.ReplaceAll(s, "$", "$$") }

func mount(name, path string) object { return object{"name": name, "mountPath": path} }

func readOnly(name, path string) object {
	return object{"name": name, "mountPath": path, "readOnly": true}
}

func volume(name, limit string) object {
	dir := object{}
	if limit != "" {
		dir["sizeLimit"] = limit
	}
	return object{"name": name, "emptyDir": dir}
}

// shortRepo is the name of a repository as part of the name of a Job and as a label: two that differ only after the
// cut, or in a character that a name can't hold, stay apart by the hash.
func shortRepo(repo string) string {
	plain := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, strings.ToLower(repo))
	// A label starts with a letter or a digit.
	plain = strings.TrimLeft(plain[:min(len(plain), 20)], "-")
	hash := sum([]byte(repo))[:6]
	if plain == "" {
		return hash
	}
	return plain + "-" + hash
}

func jobName(short string, n int) string { return fmt.Sprintf("exec-%s-%d", short, n) }
