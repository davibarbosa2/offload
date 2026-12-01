// Package ui prints offload's own messages. They go to stderr, prefixed, so stdout stays the
// command's own; the spinner only shows on a terminal, agents get one plain line instead.
package ui

import (
	"fmt"
	"os"
	"time"

	"charm.land/lipgloss/v2"
	"golang.org/x/term"
)

var (
	prefix = lipgloss.NewStyle().Faint(true).Render("offload:")
	accent = lipgloss.NewStyle().Foreground(lipgloss.Color("#8B5CF6"))
	good   = lipgloss.NewStyle().Foreground(lipgloss.Color("#22C55E"))
	bad    = lipgloss.NewStyle().Foreground(lipgloss.Color("#EF4444"))
	tty    = term.IsTerminal(int(os.Stderr.Fd()))
)

// Fail is an error in offload itself, not in the user's command. It exits with code 125.
type Fail struct{ msg string }

func (f Fail) Error() string { return f.msg }

func Failf(format string, a ...any) error { return Fail{fmt.Sprintf(format, a...)} }

func Log(format string, a ...any) {
	lipgloss.Fprintln(os.Stderr, prefix, fmt.Sprintf(format, a...))
}

func Error(err error) {
	lipgloss.Fprintln(os.Stderr, bad.Render("offload:"), err.Error())
}

// Check prints one line of `offload doctor`.
func Check(passed bool, label, fix string) {
	if passed {
		lipgloss.Fprintln(os.Stderr, good.Render("✓"), label)
		return
	}
	lipgloss.Fprintln(os.Stderr, bad.Render("✗"), label)
	lipgloss.Fprintln(os.Stderr, lipgloss.NewStyle().Faint(true).Render("  → "+fix))
}

// Working shows msg until the returned func is called.
func Working(msg string) (done func()) {
	if !tty {
		Log("%s…", msg)
		return func() {}
	}
	stop, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
		for i := 0; ; i++ {
			lipgloss.Fprint(os.Stderr, "\r"+accent.Render(frames[i%len(frames)])+" "+msg+"…")
			select {
			case <-stop:
				lipgloss.Fprint(os.Stderr, "\r\033[K")
				return
			case <-time.After(80 * time.Millisecond):
			}
		}
	}()
	return func() { close(stop); <-finished }
}
