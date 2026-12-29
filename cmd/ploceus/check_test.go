package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: a pipeline that stays green with a ploceus.yaml that can't be deployed, and one that leaves out the
// folders after the first of them that is wrong.
func TestCheckEndsWithOneWhenSomethingCantBeDeployed(t *testing.T) {
	kubetest.Kubectl(t, "false")
	root := t.TempDir()
	for name, text := range map[string]string{
		"good":  "name: good\ndeploy: [echo]\n",
		"wrong": "name: wrong\nbuild: hello\ndeploy: [echo]\n",
	} {
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "ploceus.yaml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "gone"), 0o700); err != nil { // the last folder has no ploceus.yaml
		t.Fatal(err)
	}
	var out strings.Builder
	err := dispatch([]string{"check", filepath.Join(root, "wrong"), filepath.Join(root, "good"), filepath.Join(root, "gone")}, &out)
	if err == nil || err.Error() != "2 of 3 can't be deployed" {
		t.Errorf("%v", err)
	}
	said := out.String()
	for _, want := range []string{
		"FIX   wrong (build 0, deploy 1, dev 0) build takes a map of images",
		"OK    good (build 0, deploy 1, dev 0)",
		"ERROR " + filepath.Join(root, "gone") + ": no ploceus.yaml in gone",
		"1 of 3 can be deployed",
	} {
		if !strings.Contains(said, want) {
			t.Errorf("no %q in\n%s", want, said)
		}
	}
	out.Reset()
	if err := dispatch([]string{"check", filepath.Join(root, "good")}, &out); err != nil {
		t.Errorf("a folder that can be deployed: %v %s", err, out.String())
	}
	if !strings.Contains(out.String(), "OK    good") {
		t.Errorf("%s", out.String())
	}
}

// Catches: the verb of "server" swallowing what runs in the cluster, a command that isn't wired, or one that is given
// no policies of the server to look for.
func TestServerCheck(t *testing.T) {
	kubetest.Kubectl(t, "false")
	var out strings.Builder
	if err := dispatch([]string{"server"}, &out); err == nil || !strings.Contains(err.Error(), "server runs inside the cluster") {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncase \"$*\" in *jsonpath=*server*) printf https://127.0.0.1:1;; *) echo '{\"items\":[]}';; esac\n"
	if err := os.WriteFile(filepath.Join(os.Getenv("PLOCEUS_HOME"), "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	err := dispatch([]string{"server", "check", "http://ui.example"}, &out)
	if err == nil || !strings.HasPrefix(out.String(), "address: http://ui.example\n") ||
		!strings.Contains(out.String(), "ValidatingAdmissionPolicy ploceus-pods: isn't there") {
		t.Error(err, out.String())
	}
}
