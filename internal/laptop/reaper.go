package laptop

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
)

// A killed ploceus can't end its port-forwards, and they would keep the ports. One reaper per ploceus knows them, and
// ends them when its input closes. That happens however ploceus ends.
var reaper struct {
	sync.Mutex
	pids io.WriteCloser
}

// startReaped starts a command that ends with ploceus; wait has to be used instead of cmd.Wait.
func startReaped(cmd *exec.Cmd) (wait func() error, err error) {
	reaper.Lock()
	defer reaper.Unlock()
	if reaper.pids == nil {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		helper := exec.Command(exe, "reaper")
		helper.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		pids, err := helper.StdinPipe()
		if err != nil {
			return nil, err
		}
		if err := helper.Start(); err != nil {
			return nil, err
		}
		go func() { _ = helper.Wait() }()
		reaper.pids = pids
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	pid := cmd.Process.Pid
	fmt.Fprintln(reaper.pids, pid)
	return func() error {
		err := cmd.Wait()
		reaper.Lock()
		defer reaper.Unlock()
		fmt.Fprintln(reaper.pids, -pid)
		return err
	}, nil
}

// ReaperMain reads a process id per line; a negative one has ended by itself.
func ReaperMain(in io.Reader) error {
	signal.Ignore(os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	running := map[int]bool{}
	for lines := bufio.NewScanner(in); lines.Scan(); {
		if pid, err := strconv.Atoi(lines.Text()); err != nil {
			continue
		} else if pid > 1 {
			running[pid] = true
		} else {
			delete(running, -pid)
		}
	}
	for pid := range running {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	return nil
}
