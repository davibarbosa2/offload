// Package backend defines where machines come from. A backend only provisions; offload does
// sync, setup, run and cleanup on top.
//
// A backend hands out Linux machines reachable over SSH. offload keeps one shared SSH connection
// per machine (an OpenSSH ControlMaster) and closes it after the idle timeout. The backend must
// release the machine when that connection closes, so idle machines never keep billing.
package backend

import "errors"

// ErrNoCapacity marks a Create that failed because the provider has no machine to hand out right
// now. offload then borrows one of its running machines, as it does when every slot is taken.
var ErrNoCapacity = errors.New("no capacity")

type Check struct {
	Passed     bool
	Label, Fix string
}

type Backend interface {
	Name() string
	// Workdir is where workspaces live on the machine.
	Workdir() string
	// MaxMachines is how many may run at once; past it, offload reuses a running machine.
	MaxMachines() int
	// SSHOptions reach the machine (e.g. a ProxyCommand). Closing the connection must release it.
	SSHOptions(machine, spec string) ([]string, error)
	// Accelerated reports whether spec asks for a GPU/TPU (or similarly expensive) machine.
	Accelerated(spec string) bool
	// Destination is user@host for ssh and rsync.
	Destination(machine string) string
	// Running lists this account's running machines.
	Running() ([]string, error)
	// Create starts a machine. spec is the backend's own machine type syntax. A failure for lack
	// of capacity wraps ErrNoCapacity.
	Create(machine, spec string) error
	// Release stops a machine that has no open connection.
	Release(machine string) error
	// Status prints account details (machines, balance) to stdout.
	Status() error
	// Doctor checks the backend's prerequisites: CLI installed, signed in, billing.
	Doctor() []Check
}
