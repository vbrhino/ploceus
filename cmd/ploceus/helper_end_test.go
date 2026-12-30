package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// Catches: a mode of the test program that runs on without an end.
func TestHelperModesEnd(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		env  []string
	}{
		{"removal", []string{"-test.run=^TestARemovalStopsWhenItsStdinCloses$"}, []string{"REMOVES=1"}},
		{"run command", []string{"-test.run=^TestACommandOfARun$"}, []string{"AS_MAIN=1"}},
		{"main", []string{"-test.run=^TestAsMain$"}, []string{"AS_MAIN=1"}},
		{"exec main", []string{"-test.run=^TestExecAsMain$"}, []string{"AS_MAIN=1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], c.args...)
			cmd.Stdin = strings.NewReader("")
			cmd.Env = append(append(os.Environ(), c.env...), "PLOCEUS_TEST_HELPER_END=200ms", "PLOCEUS_TEST_HELPER_HOLD=1")
			kubetest.EndsByKill(t, cmd)
		})
	}
}
