package kube_test

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vbrhino/ploceus/internal/kube"
)

// kubectl puts this script on the PATH as kubectl. Every child that "hang" starts is stopped after the test.
func kubectl(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nhang() { echo 'Error from server (NotFound) (Conflict)' >&2; sleep 60 & echo $! >> '" + dir + "/children'; wait; }\n" + body
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Cleanup(func() {
		raw, _ := os.ReadFile(filepath.Join(dir, "children"))
		for _, line := range strings.Fields(string(raw)) {
			pid, err := strconv.Atoi(line)
			if err != nil {
				continue
			}
			if child, err := os.FindProcess(pid); err == nil {
				_ = child.Kill()
			}
		}
	})
}

// Catches: a call that hangs and holds its caller, also through a child that keeps the output open, and an error that
// reads as an answer of the API server.
func TestACallEndsAtItsLimit(t *testing.T) {
	kubectl(t, "hang")
	begun := time.Now()
	_, err := kube.Cluster{Limit: time.Second}.Run(nil, "get", "namespaces")
	if took := time.Since(begun); took > 20*time.Second {
		t.Fatal("took", took)
	}
	if err == nil || err.Error() != "kubectl get: didn't end within 1s" || !kube.TimedOut(err) || kube.Forbidden(err) {
		t.Fatal(err)
	}
	if q := (kube.Quoted{}); !errors.As(err, &q) || q.Summary != "kubectl get failed" {
		t.Fatalf("%#v", err)
	}
}

// Catches: a limit where none was asked for, and an answer of the API server that is taken for a hang.
func TestACallWithinItsLimit(t *testing.T) {
	kubectl(t, `case $1 in get) sleep 1; echo ok;; *) echo 'Error from server (Conflict): no' >&2; exit 1;; esac`)
	for _, limit := range []time.Duration{0, time.Minute} {
		k := kube.Cluster{Limit: limit}
		if out, err := k.Run(nil, "get"); err != nil || out != "ok\n" {
			t.Error(limit, out, err)
		}
		if _, err := k.Run(nil, "patch"); err == nil || err.Error() != "kubectl patch: Error from server (Conflict): no" || kube.TimedOut(err) {
			t.Error(limit, err)
		}
	}
}

// Catches: a caller that gave up and reads that the cluster hung.
func TestACancelledCallIsNotOverItsLimit(t *testing.T) {
	kubectl(t, "hang")
	for name, parent := range map[string]func() (context.Context, context.CancelFunc){
		"cancelled": func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(500*time.Millisecond, cancel)
			return ctx, cancel
		},
		"its own deadline": func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 500*time.Millisecond)
		},
	} {
		ctx, cancel := parent()
		_, err := kube.Cluster{Context: ctx, Limit: time.Hour}.Run(nil, "get")
		if err == nil || kube.TimedOut(err) || ctx.Err() == nil {
			t.Error(name, err)
		}
		cancel()
	}
}

// Catches: a loop, the waker or the janitor that loses its limit, and a limit on what may take longer, such as a deploy.
func TestWhoLimitsItsCalls(t *testing.T) {
	var found []string
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				if s, ok := n.(*ast.SelectorExpr); ok && s.Sel.Name == "RunLimit" {
					found = append(found, file.Name.Name+"."+fn.Name.Name)
				}
				return true
			})
		}
		return nil
	})
	slices.Sort(found)
	want := []string{"audit.New", "backup.newCopier", "catalog.Tend", "clean.Tend", "jobs.Tend", "lifetime.Janitor", "limits.Tend", "machine.Tend", "offload.Follow", "offload.Look", "offload.Send", "offload.Start", "offload.endOnce", "readiness.Check", "rights.Tend", "server.service", "wake.Run"}
	if err != nil || !slices.Equal(found, want) || kube.RunLimit != 30*time.Second {
		t.Error(found, kube.RunLimit, err)
	}
}
