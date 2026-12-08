package machine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/davibarbosa2/offload/internal/backend"
)

// fake is a backend whose machines are a fixed list; it records what offload asks it to do.
type fake struct {
	machines []string
	released []string
	proxy    string // ProxyCommand; "false" when empty
	create   error  // what Create returns
}

func (*fake) Name() string     { return "fake" }
func (*fake) Workdir() string  { return "/w" }
func (*fake) MaxMachines() int { return 2 }
func (f *fake) SSHOptions(string, string) ([]string, error) {
	proxy := f.proxy
	if proxy == "" {
		proxy = "false"
	}
	return []string{"-o", "ProxyCommand=" + proxy}, nil
}
func (*fake) Accelerated(string) bool       { return false }
func (*fake) Destination(string) string     { return "root@fake" }
func (f *fake) Running() ([]string, error)  { return f.machines, nil }
func (f *fake) Create(string, string) error { return f.create }
func (f *fake) Release(m string) error      { f.released = append(f.released, m); return nil }
func (*fake) Status() error                 { return nil }
func (*fake) Doctor() []backend.Check       { return nil }

func machine(t *testing.T, b backend.Backend, name string) Machine {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	return Machine{Backend: b, Name: name, Spec: "cpu", Idle: time.Minute}
}

func TestFullAccountNeverBorrowsMachinesOffloadDoesNotOwn(t *testing.T) {
	b := &fake{machines: []string{"my-notebook", "training-run"}}

	_, err := machine(t, b, "agent-1").Connect()

	if err == nil || !strings.Contains(err.Error(), "none is offload's") {
		t.Fatalf("err = %v", err)
	}
}

func TestStopReleasesOnlyItsOwnPrefixedMachine(t *testing.T) {
	b := &fake{machines: []string{"default", "offload-default"}}

	if err := machine(t, b, "default").Stop(true); err != nil {
		t.Fatal(err)
	}

	if len(b.released) != 1 || b.released[0] != "offload-default" {
		t.Fatalf("released %v", b.released)
	}
}

func TestSocketPathLengthDoesNotGrowWithTheSessionName(t *testing.T) {
	short := machine(t, &fake{}, "a")
	long := short
	long.Name = strings.Repeat("agent-thread-", 20)

	if len(long.base()) != len(short.base()) || long.base() == short.base() {
		t.Fatalf("short %s, long %s", short.base(), long.base())
	}
}

func TestOnlyConnectDialsTheBackend(t *testing.T) {
	dialed := filepath.Join(t.TempDir(), "dialed")
	b := &fake{machines: []string{"offload-agent"}, proxy: "touch " + dialed}
	m := machine(t, b, "agent")

	if _, err := m.Output("true"); err == nil {
		t.Fatal("ran a command with no connection open")
	}
	if _, err := os.Stat(dialed); err == nil {
		t.Fatal("a command after Connect dialed the backend, which would start a released machine")
	}

	_, _ = m.Connect()
	if _, err := os.Stat(dialed); err != nil {
		t.Fatal("Connect did not dial the backend")
	}
}

func TestNewMachineThatCannotConnectIsReleased(t *testing.T) {
	b := &fake{} // nothing running; Create succeeds; the ProxyCommand fails

	_, err := machine(t, b, "agent").Connect()

	if err == nil || len(b.released) != 1 || b.released[0] != "offload-agent" {
		t.Fatalf("err = %v, released %v", err, b.released)
	}
}

func TestExistingMachineIsNotReleasedOnAFailedConnect(t *testing.T) {
	b := &fake{machines: []string{"offload-agent"}}

	_, err := machine(t, b, "agent").Connect()

	if err == nil || len(b.released) != 0 {
		t.Fatalf("err = %v, released %v", err, b.released)
	}
}

func TestNoCapacityBorrowsARunningOffloadMachine(t *testing.T) {
	b := &fake{machines: []string{"offload-other"}, create: fmt.Errorf("%w: busy", backend.ErrNoCapacity)}

	m, err := machine(t, b, "agent").Connect()

	// The fake cannot dial, so the borrowed connect fails, but it targets the running machine.
	if m.Name != "other" || err == nil || !strings.Contains(err.Error(), "'other'") {
		t.Fatalf("name=%q err=%v", m.Name, err)
	}
}

func TestNoCapacityWithNothingToBorrowFails(t *testing.T) {
	b := &fake{create: fmt.Errorf("%w: busy", backend.ErrNoCapacity)}

	if _, err := machine(t, b, "agent").Connect(); !errors.Is(err, backend.ErrNoCapacity) {
		t.Fatalf("err = %v", err)
	}
}
