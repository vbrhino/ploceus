package deploy

import (
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vbrhino/ploceus/internal/config"
	"github.com/vbrhino/ploceus/internal/kube"
	"github.com/vbrhino/ploceus/internal/stop"
)

// inPod is the Tools of a pod: the programs themselves are there.
type inPod struct {
	buildctl, certs string // the program that asks the builder, and the folder with the certificate it shows
}

// Command gets an environment made from nothing, as a container of docker does: of this process only PATH and HOME.
func (inPod) Command(k kube.Cluster, files, vars map[string]string, command ...string) *exec.Cmd {
	args := slices.Clone(command[1:])
	for i, a := range args {
		if here, ok := files[a]; ok {
			args[i] = here
		}
	}
	cmd := exec.Command(command[0], args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "KUBECONFIG=" + k.Config}
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		cmd.Env = append(cmd.Env, name+"="+vars[name])
	}
	return cmd
}

func (p inPod) Build(k kube.Cluster, b Build, out io.Writer) (digest string, err error) {
	meta, err := os.CreateTemp("", "build-*.json")
	if err != nil {
		return "", err
	}
	defer os.Remove(meta.Name())
	meta.Close()
	args := []string{"--addr", builder,
		"--tlscacert", filepath.Join(p.certs, "ca.pem"), "--tlscert", filepath.Join(p.certs, "cert.pem"), "--tlskey", filepath.Join(p.certs, "key.pem"),
		"build", "--frontend", "dockerfile.v0",
		"--local", "context=" + b.Context, "--local", "dockerfile=" + filepath.Dir(b.Dockerfile), "--opt", "filename=" + filepath.Base(b.Dockerfile),
		"--output", "type=image,name=" + registry + "/" + b.Repo + ":dev,push=true",
		"--metadata-file", meta.Name(), "--progress", "plain"}
	if b.Target != "" {
		args = append(args, "--opt", "target="+b.Target)
	}
	for _, a := range b.Args {
		if strings.Contains(a, "=") { // one without a value would be taken from a laptop, and a pod has none to give
			args = append(args, "--opt", "build-arg:"+a)
		}
	}
	args = append(args, "--opt", "build-arg:BUILDKIT_CACHE_MOUNT_NS="+k.NS) // as on a laptop
	cmd := exec.Command(p.buildctl, args...)
	stdout, stderr := piped(out), piped(out)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err = cmd.Run()
	stdout.Close()
	stderr.Close()
	if err != nil {
		return "", err
	}
	return digestOf(meta.Name())
}

func (inPod) Has(image string) (has, asked bool) {
	code, err := exec.Command("curl", "-sI", "-m", "5", "-o", "/dev/null", "-w", "%{http_code}", "-H", "Accept: "+manifestTypes, image).Output()
	return err == nil && string(code) == "200", true
}

// asInPod makes this process deploy as a pod does, and print to out. The function it returns puts all back.
func asInPod(out io.Writer) (*printer, func()) {
	wasTools, wasOutput, wasScratch := tools, output, scratch
	p := newPrinter(out, printLimit)
	tools, output, scratch = inPod{config.Env("PLOCEUS_BUILDCTL", "buildctl"), config.Env("PLOCEUS_BUILDER_CERTS", "/builder")}, p, os.TempDir
	return p, func() {
		p.flush()
		tools, output, scratch = wasTools, wasOutput, wasScratch
	}
}

// PrepareJob is Prepare in the pod of a Job: everything before the deploy commands. The entry of the deploy is that of
// the Job, and stays open for ApplyJob. A failure closes it, unless ploceus.yaml can't be read: then the entry wasn't
// taken up yet. Nothing outside s.Dir is read or built.
func PrepareJob(out io.Writer, s Source, k kube.Cluster, job string) (p Prepared, err error) {
	defer stop.Gently()()
	printed, restore := asInPod(out)
	defer restore()
	watch = &stopwatch{begun: time.Now()}
	m, err := loadInside(s.Dir)
	if err != nil {
		return p, err
	}
	defer func() { _ = m.src.root.Close() }()
	a, err := resume(k, m.name, job)
	if err != nil {
		return p, err
	}
	p, _, err = m.prepare(k, s, a)
	if err != nil {
		a.end(err)
		return p, printed.hideIn(err)
	}
	a.quiet()
	p.Begun, p.Steps, p.At = watch.begun, watch.names, watch.at
	return p, nil
}

// ApplyJob is Apply in the pod of a Job: the deploy commands, the record and the wait, then the end of the entry.
func ApplyJob(out io.Writer, dir string, k kube.Cluster, job string, p Prepared) error {
	defer stop.Gently()()
	printed, restore := asInPod(out)
	defer restore()
	watch = &stopwatch{begun: p.Begun, names: slices.Clone(p.Steps), at: slices.Clone(p.At)}
	m, err := loadInside(dir)
	if err != nil {
		return err
	}
	defer func() { _ = m.src.root.Close() }()
	a, err := resume(k, m.name, job)
	if err != nil {
		return err
	}
	took, before, err := timed(a, func() error {
		vars, err := m.variables(k, p.Commit, a)
		if err != nil {
			return err
		}
		maps.Copy(vars, p.Vars)
		return m.apply(k, vars, a, p)
	})
	if err != nil {
		return printed.hideIn(err)
	}
	step("Done")
	printTimes(output, took, before)
	return nil
}
