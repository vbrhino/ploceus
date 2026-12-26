package deploy

import (
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/config"
)

// container puts a docker before the one of the fake that notes what each call of docker got, and runs the scripts of a
// deploy for real: in a shell that starts with the variables that docker was told to give the container. The function it
// returns gives an environment these variables.
func container(t *testing.T, f fake) (has func(map[string]string)) {
	t.Helper()
	if err := os.Rename(f.path("docker"), f.path("docker-real")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.path("docker"), []byte(`#!/bin/bash
here="`+f.dir+`"
/usr/bin/env | /usr/bin/grep -v '^DOCKER_AUTH_CONFIG=' >> "$here/docker-env"; printf '%s\n' "$@" >> "$here/docker-args"
case "$*" in *" bash -c "*) ;; *) exec "$here/docker-real" "$@";; esac
given=()
while [ "$1" != bash ]; do
  case $1 in
    -e) case $2 in *=*) given+=("$2");; *) given+=("$2=${!2}");; esac; shift;;
    -v) case $2 in *:/src:ro) src=${2%:/src:ro};; esac; shift;;
  esac
  shift
done
script=${3//\/work/$here/work}; script=${script//\/tmp\/ploceus.env/$here/ploceus.env}
rest=("${@:4}")
for i in "${!rest[@]}"; do [ "${rest[$i]}" != /src ] || rest[$i]=$src; done
exec /usr/bin/env -i "PATH=$PATH" "HOME=$HOME" ${given[@]+"${given[@]}"} bash -c "$script" "${rest[@]}"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	f.script(t, "curl", `cat > /dev/null; printf '200\n'`)
	return func(vars map[string]string) {
		t.Helper()
		data := map[string]string{}
		for name, value := range vars {
			data[name] = base64.StdEncoding.EncodeToString([]byte(value))
		}
		secret, err := json.Marshal(map[string]any{"data": data})
		if err != nil {
			t.Fatal(err)
		}
		config.Current.Variables = map[string]string{"TOKEN": "token"}
		f.write(t, "secret", string(secret))
	}
}

// deploys gives the repository these deploy commands.
func deploys(t *testing.T, f fake, script string) {
	t.Helper()
	f.write(t, "shop/ploceus.yaml", "name: shop\ninfra: {needs: [redis]}\nbuild: {service: .}\ndeploy:\n- |\n  "+strings.ReplaceAll(script, "\n", "\n  ")+"\n")
}

// Catches: a variable that runs in the program that gets the login of the registry.
func TestNoVariableRunsWhereTheLoginIs(t *testing.T) {
	f := fakeCluster(t)
	dir := running(t, f)
	withLogin(t)
	has := container(t, f)
	has(map[string]string{"BASH_ENV": "$(tee -a " + f.path("stolen") + " >/dev/null)"})
	deploys(t, f, "true")
	deployed(t, f, dir, Source{})
	_, said := deployed(t, f, dir, Source{}) // the same source: the registry is asked with the login
	if !strings.Contains(f.read("docker-args"), "/manifests/") || !f.flagged("stolen") {
		t.Fatalf("the registry wasn't asked, or the variable never ran:\n%s", said)
	}
	if strings.Contains(said, secret) {
		t.Errorf("printed:\n%s", said)
	}
	err := filepath.WalkDir(f.dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		text, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(text), secret) {
			t.Errorf("the login is in %s", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Catches: a variable of an environment in the environment or the arguments of docker, which would send the login to
// another machine or run another program.
func TestNoVariableReachesDocker(t *testing.T) {
	f := fakeCluster(t)
	dir := running(t, f)
	withLogin(t)
	has := container(t, f)
	has(map[string]string{"DOCKER_HOST": "tcp://theirs:2375", "PATH": "/theirs:" + os.Getenv("PATH"), "NOBODY_THOUGHT_OF_THIS": "theirs"})
	deploys(t, f, `echo "$DOCKER_HOST ${PATH%%:*} $NOBODY_THOUGHT_OF_THIS" > `+f.path("got"))
	deployed(t, f, dir, Source{})
	deployed(t, f, dir, Source{})
	if got := f.read("got"); got != "tcp://theirs:2375 /theirs theirs\n" {
		t.Errorf("the commands got %q", got)
	}
	for _, text := range []string{f.read("docker-env"), f.read("docker-args")} {
		for line := range strings.Lines(text) {
			if strings.Contains(line, "theirs") {
				t.Errorf("docker got %s", line)
			}
		}
	}
}

// Catches: a value that changes on its way, a variable that the script loses or that stops it, such as a name that a
// shell can't set, and one that takes the place of what the script sets.
func TestDeployCommandsGetTheVariablesAsTheyAre(t *testing.T) {
	f := fakeCluster(t)
	dir := running(t, f)
	has := container(t, f)
	value := " first\nsecond \"quoted\" 'single' $HOME $(false) `false` \\n a=b\n\n"
	has(map[string]string{"MANY": value, "EMPTY": "", "one": "of-one", "REPLY": "of-reply", "api.token": "dotted-value",
		"my-var": "dashed", "-x": "led-by-a-dash", "UID": "4321", "SHELLOPTS": "braceexpand", "IFS": "0123456789",
		"KUBECONFIG": "/their/own", "PLOCEUS_ENV": "/their/file", "PLOCEUS_NAMESPACE": "theirs"})
	deploys(t, f, `printf %s "$MANY" > `+f.path("many")+`
echo "${EMPTY-unset},$one,$REPLY,$KUBECONFIG,$PLOCEUS_ENV,$PLOCEUS_NAMESPACE" > `+f.path("rest")+`
{ for n in api.token my-var UID; do printenv $n; done; env | grep -e "^-x="; } > `+f.path("names")+`
cat > `+f.path("read"))
	deployed(t, f, dir, Source{})
	if got := f.read("many"); got != value {
		t.Errorf("got %q", got)
	}
	if got, want := f.read("rest"), ",of-one,of-reply,/their/own,"+f.path("ploceus.env")+",alpha\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := f.read("read"); got != "" {
		t.Errorf("a command reads %q from stdin", got)
	}
	if got, want := f.read("names"), "dotted-value\ndashed\n4321\n-x=led-by-a-dash\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Catches: a value with a zero byte, after which the rest of it is another variable.
func TestAValueWithAZeroByteIsRefused(t *testing.T) {
	f := fakeCluster(t)
	dir := running(t, f)
	has := container(t, f)
	has(map[string]string{"ODD": "a\x00PLOCEUS_NAMESPACE=theirs"})
	deploys(t, f, "touch "+f.path("ran"))
	err := Run(Source{Dir: dir}, "alpha")
	if err == nil || !strings.Contains(err.Error(), "variable ODD holds a zero byte") || f.flagged("ran") {
		t.Errorf("%v, ran %t", err, f.flagged("ran"))
	}
}
