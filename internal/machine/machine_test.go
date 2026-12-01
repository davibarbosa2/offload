package machine

import (
	"strings"
	"testing"
	"time"

	"github.com/davibarbosa2/offload/internal/backend"
)

// fake is a backend whose machines are a fixed list; it records what offload asks it to do.
type fake struct {
	machines []string
	released []string
}

func (*fake) Name() string     { return "fake" }
func (*fake) Workdir() string  { return "/w" }
func (*fake) MaxMachines() int { return 2 }
func (*fake) SSHOptions(string, string) ([]string, error) {
	return []string{"-o", "ProxyCommand=false"}, nil
}
func (*fake) Destination(string) string    { return "root@fake" }
func (f *fake) Running() ([]string, error) { return f.machines, nil }
func (*fake) Create(string, string) error  { return nil }
func (f *fake) Release(m string) error     { f.released = append(f.released, m); return nil }
func (*fake) Status() error                { return nil }
func (*fake) Doctor() []backend.Check      { return nil }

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
