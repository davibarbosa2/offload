// Package machine reaches a named machine from a backend over one shared SSH connection.
//
// The connection is an OpenSSH ControlMaster. ControlPersist closes it after Idle with no command
// running, and the backend then releases the machine. So a machine lives exactly as long as
// something uses it, with no timer or daemon.
package machine

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/davibarbosa2/offload/internal/backend"
	"github.com/davibarbosa2/offload/internal/sh"
	"github.com/davibarbosa2/offload/internal/ui"
)

type Machine struct {
	Backend backend.Backend
	Name    string
	Spec    string
	Idle    time.Duration // without a running command, then the machine is released
}

// StateDir holds the control sockets and locks.
func StateDir() string {
	if d := os.Getenv("XDG_CACHE_HOME"); d != "" {
		return filepath.Join(d, "offload")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache", "offload")
}

// Prefix marks the backend machines offload owns, so it never touches, reuses or stops others.
const Prefix = "offload-"

// id is the machine's name at the backend.
func (m Machine) id() string { return Prefix + m.Name }

// running lists offload's machines (names without the prefix) and how many run in total.
func (m Machine) running() (ours []string, total int, err error) {
	all, err := m.Backend.Running()
	for _, name := range all {
		if rest, ok := strings.CutPrefix(name, Prefix); ok {
			ours = append(ours, rest)
		}
	}
	return ours, len(all), err
}

// base is the path prefix of this machine's socket and lock. Unix socket paths are capped at
// 104 bytes on macOS, so the name is hashed to a fixed length rather than used as is.
func (m Machine) base() string {
	sum := sha1.Sum([]byte(m.Backend.Name() + "\x00" + m.Name))
	return filepath.Join(StateDir(), hex.EncodeToString(sum[:6]))
}

// common are the ssh options of every connection to this machine.
func (m Machine) common() []string {
	return []string{
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR",
		"-o", "ServerAliveInterval=30",
		"-o", "ControlPath=" + m.base() + ".sock",
		"-o", fmt.Sprintf("ControlPersist=%ds", int(m.Idle.Seconds())),
	}
}

// SSH is the ssh command line (without destination) for everything after Connect. It only rides
// the shared connection: with the master gone it fails instead of dialing the backend, which would
// start a released machine again. (ssh keeps the first value of an option, so these come first.)
func (m Machine) SSH() []string {
	return slices.Concat([]string{"ssh", "-o", "ControlMaster=no", "-o", "ProxyCommand=false"}, m.common())
}

// master is the ssh command line that opens the shared connection through the backend.
func (m Machine) master() ([]string, error) {
	opts, err := m.Backend.SSHOptions(m.id(), m.Spec)
	if err != nil {
		return nil, err
	}
	return slices.Concat([]string{"ssh"}, opts, []string{"-o", "ControlMaster=yes"}, m.common()), nil
}

func (m Machine) Destination() string { return m.Backend.Destination(m.id()) }

func (m Machine) ssh(args ...string) *exec.Cmd {
	full := slices.Concat(m.SSH(), args)
	return exec.Command(full[0], full[1:]...)
}

func (m Machine) Connected() bool {
	return m.ssh("-O", "check", m.Destination()).Run() == nil
}

// Connect opens the connection, starting the machine if needed, and returns the machine actually
// used: with every slot taken, it falls back to a running machine rather than failing.
func (m Machine) Connect() (Machine, error) {
	masterSSH, err := m.master()
	if err != nil {
		return m, err
	}
	if m.Connected() {
		return m, nil
	}
	unlock, err := m.lock()
	if err != nil {
		return m, err
	}
	defer unlock()
	if m.Connected() {
		return m, nil
	}
	running, total, err := m.running()
	if err != nil {
		return m, err
	}
	created := false
	if !slices.Contains(running, m.Name) {
		if limit := m.Backend.MaxMachines(); total >= limit {
			if len(running) == 0 {
				return m, ui.Failf("all %d %s machines are running and none is offload's; stop one first", limit, m.Backend.Name())
			}
			unlock()
			return m.borrow(running, fmt.Sprintf("all %d %s machines are running", limit, m.Backend.Name()))
		}
		if err := m.Backend.Create(m.id(), m.Spec); err != nil {
			if errors.Is(err, backend.ErrNoCapacity) {
				if len(running) > 0 {
					unlock()
					return m.borrow(running, err.Error())
				}
				return m, fmt.Errorf("%w; try again in a few minutes", err)
			}
			return m, err
		}
		created = true
	}
	master := exec.Command(masterSSH[0], append(masterSSH[1:], "-fN", m.Destination())...)
	master.Stderr = os.Stderr
	if err := master.Run(); err != nil {
		if created { // nothing holds it, so nothing would ever release it
			_ = m.Backend.Release(m.id())
			return m, ui.Failf("could not connect to the new machine '%s' (%s); released it", m.Name, m.Backend.Name())
		}
		return m, ui.Failf("could not connect to '%s' (%s)", m.Name, m.Backend.Name())
	}
	return m, nil
}

// borrow connects to one of offload's running machines instead of starting this one. Commands
// there share its CPU, so they run slower, but they run.
func (m Machine) borrow(running []string, why string) (Machine, error) {
	sort.Strings(running)
	other := running[0]
	if slices.Contains(running, "default") {
		other = "default"
	}
	ui.Log("%s; using offload's '%s'", why, other)
	m.Name = other
	return m.Connect()
}

// Run runs a command line on the machine with stdio attached and returns its exit code. If offload
// is interrupted or killed, the remote command's process group is killed too, rather than left
// running orphaned. The remote side must record its process group in /tmp/offload-jobs/$OFFLOAD_JOB.
func (m Machine) Run(env map[string]string, command []string) (int, error) {
	id := make([]byte, 6)
	_, _ = rand.Read(id)
	job := hex.EncodeToString(id)
	words := []string{"env", "OFFLOAD_JOB=" + job}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		words = append(words, k+"="+env[k])
	}
	words = append(words, command...)
	args := []string{}
	if term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) {
		args = append(args, "-t")
	}
	cmd := m.ssh(append(args, m.Destination(), sh.Quote(words))...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr

	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case err := <-exited:
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode(), nil
		}
		return 0, err
	case sig := <-signals:
		// Stop the remote command, but never hang on a dead connection: give up after a few
		// seconds, or at once on a second signal.
		ui.Log("stopping the command on '%s'… (again to quit now)", m.Name)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		base := m.SSH()
		line := fmt.Sprintf("pgid=$(cat /tmp/offload-jobs/%[1]s 2>/dev/null) && rm -f /tmp/offload-jobs/%[1]s && kill -TERM -- -$pgid", job)
		kill := exec.CommandContext(ctx, base[0], append(base[1:], m.Destination(), line)...)
		killed := make(chan struct{})
		go func() { _ = kill.Run(); close(killed) }()
		select {
		case <-killed:
		case <-signals:
		case <-ctx.Done():
		}
		_ = cmd.Process.Signal(syscall.SIGTERM)
		<-exited
		return 128 + int(sig.(syscall.Signal)), nil
	}
}

// Output runs a shell command line on the machine and returns its stdout.
func (m Machine) Output(line string) ([]byte, error) {
	cmd := m.ssh(m.Destination(), line)
	cmd.Stderr = os.Stderr
	return cmd.Output()
}

// Rsync runs rsync with the shared connection as its transport.
func (m Machine) Rsync(args ...string) *exec.Cmd {
	return exec.Command("rsync", append([]string{"-e", sh.Quote(m.SSH())}, args...)...)
}

// Stop releases the machine. Without now, commands still running finish first.
func (m Machine) Stop(now bool) error {
	if m.Connected() {
		op := "stop"
		if now {
			op = "exit"
		}
		_ = m.ssh("-O", op, m.Destination()).Run()
		if now {
			ui.Log("'%s' released", m.Name)
		} else {
			ui.Log("'%s' will be released once running commands end", m.Name)
		}
		return nil
	}
	running, _, err := m.running()
	if err != nil {
		return err
	}
	if !slices.Contains(running, m.Name) {
		ui.Log("'%s' is not running", m.Name)
		return nil
	}
	ui.Log("'%s' released", m.Name)
	return m.Backend.Release(m.id())
}

func (m Machine) lock() (unlock func(), err error) {
	if err := os.MkdirAll(StateDir(), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(m.base()+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	released := false
	return func() {
		if !released {
			released = true
			f.Close()
		}
	}, nil
}
