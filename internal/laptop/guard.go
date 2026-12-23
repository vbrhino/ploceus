package laptop

import (
	"bufio"
	"errors"
	"fmt"
	"github.com/vbrhino/ploceus/internal/lease"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The guard is a process between ploceus and the local command. It stops the command when renewals stay away and when
// ploceus itself is gone, killed or suspended. The command gets its own process group: build tools start the real program
// as a child. Both live in their own session, so Ctrl-C only reaches ploceus.
//
//	fd 3  a line per successful renewal: when it was sent, in Unix milliseconds
//	fd 4  one line back: the process group of the command
func GuardMain(command []string) error {
	in, out := os.NewFile(3, "renewals"), os.NewFile(4, "group")
	syscall.CloseOnExec(3)
	syscall.CloseOnExec(4)
	told := make(chan os.Signal, 1)
	signal.Notify(told, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	renewals := make(chan int64)
	go func() {
		defer close(renewals)
		for lines := bufio.NewScanner(in); lines.Scan(); {
			if ms, err := strconv.ParseInt(lines.Text(), 10, 64); err == nil {
				renewals <- ms
			}
		}
	}()
	ms, ok := <-renewals
	last := renewal{ms, time.Now()}
	if stop, _ := lease.Overdue(last.age(time.Now())); !ok || stop || len(command) == 0 {
		return errors.New("the command was not started: no recent contact with the cluster")
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	group := cmd.Process.Pid
	fmt.Fprintln(out, group)
	out.Close()
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	var result error
	var killAt time.Time
	finished, warned := false, false
	stop := func() {
		if killAt.IsZero() {
			killAt = time.Now().Add(lease.StopGrace)
			_ = syscall.Kill(-group, syscall.SIGTERM)
		}
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case ms, ok := <-renewals:
			if ok {
				last = renewal{ms, time.Now()}
			} else {
				renewals = nil
				stop()
			}
		case <-told:
			stop()
		case result = <-ended:
			finished = true
			stop() // what it left behind has to go too
		case <-tick.C:
		}
		late, tooLate := lease.Overdue(last.age(time.Now()))
		if late {
			stop()
		}
		if !killAt.IsZero() && (tooLate || time.Now().After(killAt)) {
			_ = syscall.Kill(-group, syscall.SIGKILL)
			if !warned && time.Now().After(killAt.Add(lease.StopGrace)) {
				warned = true
				fmt.Fprintf(os.Stderr, "process group %d can't be stopped; end it by hand\n", group)
			}
		}
		if finished && groupGone(group) {
			return result
		}
	}
}

func groupGone(group int) bool { return errors.Is(syscall.Kill(-group, 0), syscall.ESRCH) }

// renewal is judged by wall clock, because a sleeping laptop stops the monotonic one, and also by the monotonic clock in
// case somebody sets the time back.
type renewal struct {
	sent     int64
	received time.Time
}

func (r renewal) age(now time.Time) time.Duration {
	return max(time.Duration(now.UnixMilli()-r.sent)*time.Millisecond, now.Sub(r.received))
}

// guarded is the guard as ploceus sees it.
type guarded struct {
	cmd      *exec.Cmd
	renewals *os.File
	group    chan int
}

func startGuarded(command, environ []string, sent time.Time) (*guarded, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	renewals, write, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer renewals.Close()
	read, group, err := os.Pipe()
	if err != nil {
		write.Close()
		return nil, err
	}
	defer group.Close()
	cmd := exec.Command(exe, append([]string{"guard", "--"}, command...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.Env = os.Stdin, os.Stdout, os.Stderr, environ
	cmd.ExtraFiles = []*os.File{renewals, group}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	g := &guarded{cmd, write, make(chan int, 1)}
	if err := cmd.Start(); err != nil {
		write.Close()
		read.Close()
		return nil, err
	}
	g.renew(sent)
	go func() {
		defer read.Close()
		line, _ := bufio.NewReader(read).ReadString('\n')
		id, _ := strconv.Atoi(strings.TrimSpace(line))
		g.group <- id
	}()
	return g, nil
}

func (g *guarded) renew(sent time.Time) { fmt.Fprintln(g.renewals, sent.UnixMilli()) }

func (g *guarded) stop() { _ = g.cmd.Process.Signal(syscall.SIGTERM) }

// wait returns when nothing of the command runs any more, also when somebody killed the guard.
func (g *guarded) wait() error {
	err := g.cmd.Wait()
	g.renewals.Close()
	if group := <-g.group; group > 0 {
		for !groupGone(group) {
			_ = syscall.Kill(-group, syscall.SIGKILL)
			time.Sleep(50 * time.Millisecond)
		}
	}
	return err
}
