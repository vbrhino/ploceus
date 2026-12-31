package offload

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/vbrhino/ploceus/internal/kubetest"
)

// unpacks unpacks an archive with one file into parent/reports.
func unpacks(t *testing.T, parent string, archive []byte) (Unpacked, error) {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "archive")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.Write(archive); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	return unpackInto(context.Background(), root, "reports", file, errors.New("there already"))
}

// Catches: half of the reports under their name, after an unpacking that failed or a process that was killed in it.
func TestReportsGetTheirNameWhenTheyAreWhole(t *testing.T) {
	if parent := os.Getenv("UNPACK_AND_DIE"); parent != "" {
		unpack = func(r io.Reader, root *os.Root) (Unpacked, error) {
			if _, err := Unpack(r, root); err != nil {
				t.Error(err)
			}
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {}
		}
		archive, err := os.ReadFile(os.Getenv("UNPACK_ARCHIVE"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = unpacks(t, parent, archive)
		t.Fatal("still there: ", err)
	}
	archive, _ := reportArchive(t, tarItem{name: "r.xml", body: []byte("report"), typ: tar.TypeReg})

	t.Run("fails halfway", func(t *testing.T) {
		parent := t.TempDir()
		set(t, &unpack, func(r io.Reader, root *os.Root) (Unpacked, error) {
			got, err := Unpack(r, root)
			if _, e := os.Lstat(filepath.Join(parent, "reports")); !os.IsNotExist(e) {
				t.Errorf("reports is there while it is unpacked: %v", e)
			}
			return got, errors.Join(err, errors.New("the disk is full"))
		})
		if _, err := unpacks(t, parent, archive); err == nil {
			t.Fatal("no error")
		}
		if got := entriesIn(t, parent); len(got) != 0 {
			t.Errorf("left %v", got)
		}
	})
	t.Run("killed halfway", func(t *testing.T) {
		parent := t.TempDir()
		kept := filepath.Join(t.TempDir(), "archive")
		if err := os.WriteFile(kept, archive, 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestReportsGetTheirNameWhenTheyAreWhole$")
		cmd.Env = append(os.Environ(), "UNPACK_AND_DIE="+parent, "UNPACK_ARCHIVE="+kept)
		kubetest.EndsByKill(t, cmd)
		if got := entriesIn(t, parent); len(got) != 1 || !strings.HasPrefix(got[0], ".reports-") {
			t.Errorf("left %v", got)
		}
	})
	t.Run("an empty folder came meanwhile", func(t *testing.T) {
		parent := t.TempDir()
		set(t, &unpack, func(r io.Reader, root *os.Root) (Unpacked, error) {
			if err := os.Mkdir(filepath.Join(parent, "reports"), 0o700); err != nil {
				t.Error(err)
			}
			return Unpack(r, root)
		})
		if _, err := unpacks(t, parent, archive); err == nil || err.Error() != "there already" {
			t.Fatal(err)
		}
		if got := entriesIn(t, filepath.Join(parent, "reports")); len(got) != 0 || len(entriesIn(t, parent)) != 1 {
			t.Errorf("reports holds %v", got)
		}
	})
}

// Catches: done after reports that didn't come for a reason of this machine, so no later follow can fetch them; and a
// follow that may not end the pod doing it.
func TestAFollowKeepsThePodWhenItShould(t *testing.T) {
	for name, c := range map[string]struct {
		blocked, keep bool
		taken         bool // something gets the name while the archive is unpacked
		done          int
	}{
		"all came":                    {done: 1},
		"the folder can't be made":    {blocked: true},
		"the name is taken meanwhile": {taken: true},
		"the run of somebody else":    {keep: true},
	} {
		t.Run(name, func(t *testing.T) {
			cl, p, f, run := followSetup(t)
			archive, rep := reportArchive(t, tarItem{name: "r.xml", body: []byte("report")})
			putReports(t, f, archive, rep)
			parent := filepath.Join(t.TempDir(), "in the way")
			if c.blocked {
				if err := os.WriteFile(parent, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.taken {
				set(t, &unpack, func(r io.Reader, root *os.Root) (Unpacked, error) {
					if err := os.WriteFile(filepath.Join(parent, "reports"), nil, 0o600); err != nil {
						t.Error(err)
					}
					return Unpack(r, root)
				})
			}
			cl.OnExec(p.answer)
			var out bytes.Buffer
			var lines heard
			unfetched := 0
			end, _, err := Follow(context.Background(), env(), run, &out, lines.say, filepath.Join(parent, "reports"),
				FollowOptions{KeepPod: c.keep, Unfetched: func() { unfetched++ }})
			if err != nil || end == nil {
				t.Fatalf("end %+v err %v", end, err)
			}
			if got := p.count("done"); got != c.done || (unfetched == 1) != (c.blocked || c.taken) {
				t.Errorf("done asked %d times, unfetched %d; said %q", got, unfetched, lines)
			}
		})
	}
}
