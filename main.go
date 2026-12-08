// offload runs a repo's heavy commands (test suites, typecheck, builds) on a disposable remote
// machine, with output and exit code as if they ran locally.
package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/charmbracelet/fang"
	"github.com/spf13/cobra"

	"github.com/davibarbosa2/offload/internal/backend"
	"github.com/davibarbosa2/offload/internal/backend/colab"
	"github.com/davibarbosa2/offload/internal/machine"
	"github.com/davibarbosa2/offload/internal/sh"
	"github.com/davibarbosa2/offload/internal/ui"
	"github.com/davibarbosa2/offload/internal/workspace"
	"github.com/davibarbosa2/offload/payload"
	"github.com/davibarbosa2/offload/skills/offload"
)

// version is set by the release build (-ldflags "-X main.version=..."); `go install ...@vX.Y.Z`
// builds get it from the module version instead.
var version = ""

func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "dev"
}

var backends = map[string]func() backend.Backend{
	"colab": func() backend.Backend { return colab.New() },
}

// exitCode carries the remote command's exit status out of cobra without printing anything.
type exitCode int

func (e exitCode) Error() string { return "exit " + strconv.Itoa(int(e)) }

// target holds the flags shared by every command that reaches a machine.
type target struct {
	backend, session, vm, idle string
}

func (t *target) register(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&t.backend, "backend", "", "where machines come from [$OFFLOAD_BACKEND, default colab]")
	f.StringVarP(&t.session, "session", "s", "", "machine name; give each agent or thread its own [$OFFLOAD_SESSION, $OFFLOAD_SESSION_FROM, default \"default\"]")
	f.StringVar(&t.vm, "vm", "", "machine type when it is created, e.g. cpu, high-mem, gpu:T4 [$OFFLOAD_VM, default cpu]")
	f.StringVar(&t.idle, "idle", "", "release the machine after this long with no command running [$OFFLOAD_IDLE, default 20m]")
}

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// userDefaults holds the config.toml values a repo's .offload.toml may override. The other
// OFFLOAD_* values become environment defaults in loadUserDefaults.
var userDefaults = map[string]string{}

// repoOverridable are the settings .offload.toml can also set; there the repo beats config.toml.
var repoOverridable = []string{"OFFLOAD_BACKEND", "OFFLOAD_VM"}

// machine resolves flags > environment > .offload.toml > ~/.config/offload/config.toml > defaults.
// A repo's .offload.toml may not pick an accelerated (GPU/TPU) machine: those bill far more, so
// only the user picks them.
func (t *target) machine(cfg workspace.Config) (machine.Machine, error) {
	pick := func(flag, env, config, def string) (value string, fromRepo bool) {
		for _, v := range []string{flag, os.Getenv(env)} {
			if v != "" {
				return v, false
			}
		}
		if config != "" {
			return config, true
		}
		if v := userDefaults[env]; v != "" {
			return v, false
		}
		return def, false
	}
	name, _ := pick(t.backend, "OFFLOAD_BACKEND", cfg.Backend, "colab")
	newBackend, ok := backends[name]
	if !ok {
		return machine.Machine{}, ui.Failf("unknown backend %q; available: %s", name, strings.Join(slices.Sorted(maps.Keys(backends)), ", "))
	}
	b := newBackend()
	session, _ := pick(t.session, "OFFLOAD_SESSION", "", sessionFrom())
	if session == "" {
		session = "default"
	}
	if !validName.MatchString(session) {
		return machine.Machine{}, ui.Failf("session name %q: use letters, digits, '.', '_' and '-'", session)
	}
	rawIdle, _ := pick(t.idle, "OFFLOAD_IDLE", "", "20m")
	idle, err := time.ParseDuration(rawIdle)
	if err != nil || idle < time.Minute {
		return machine.Machine{}, ui.Failf("idle timeout %q: use a duration of at least 1m, like 20m", rawIdle)
	}
	spec, fromRepo := pick(t.vm, "OFFLOAD_VM", cfg.VM, "cpu")
	if fromRepo && b.Accelerated(spec) {
		return machine.Machine{}, ui.Failf("%s asks for vm = %q; GPU/TPU machines bill far more, so only --vm, OFFLOAD_VM or ~/.config/offload/config.toml can pick one", workspace.ConfigFile, spec)
	}
	return machine.Machine{Backend: b, Name: session, Spec: spec, Idle: idle}, nil
}

func runCmd() *cobra.Command {
	var t target
	var pull, git bool
	cmd := &cobra.Command{
		Use:   "run [flags] COMMAND [ARGS...]",
		Short: "Run a command on the machine, from the same folder, with your uncommitted changes",
		Long: `Syncs the repo (uncommitted changes included; .git and .gitignored files left out), installs
dependencies when the lockfile changed, runs COMMAND from the same subfolder and streams its output.
The exit code is COMMAND's own; 125 means offload itself failed.

One quoted argument runs through bash.`,
		Example: `  offload run pnpm test
  offload run 'pnpm lint && pnpm typecheck'
  offload run --pull pnpm format
  OFFLOAD_SESSION=agent-1 offload run uv run pytest -n 8`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(t, pull, git, args)
		},
	}
	cmd.Flags().SetInterspersed(false) // everything after COMMAND belongs to COMMAND
	t.register(cmd)
	cmd.Flags().BoolVar(&pull, "pull", false, "bring back files the command changed (formatters, --fix, snapshots)")
	cmd.Flags().BoolVar(&git, "git", false, "also send git history, for commands that read it (regular clones and git worktrees)")
	return cmd
}

func run(t target, pull, git bool, command []string) error {
	if len(command) == 1 && strings.ContainsAny(command[0], " \t\n") {
		command = []string{"bash", "-c", command[0]}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	ws, err := workspace.At(cwd)
	if err != nil {
		return err
	}
	m, err := t.machine(ws.Config)
	if err != nil {
		return err
	}
	install := ws.Install()

	// Tool versions to mirror on the machine. `pnpm -v` takes ~1 s, so it runs during the sync.
	env := map[string]string{"OFFLOAD_SUBDIR": ws.Subdir}
	pm, pmVersion := "", func() string { return "" }
	if install != nil {
		env["OFFLOAD_INSTALL_DIR"], env["OFFLOAD_INSTALL"], env["OFFLOAD_FINGERPRINT"] = install.Dir, install.Command, install.Fingerprint
		if install.Tool != "" {
			pm, pmVersion = install.Tool, background(install.Tool, "-v")
		}
	}
	if ws.UsesNode() {
		if out, err := exec.Command("node", "-v").Output(); err == nil {
			env["OFFLOAD_NODE"] = strings.TrimSpace(string(out))
		}
	}
	// Runs during the connect; its variables reach the machine in a file, never on a command line.
	extraEnv := func() ([]string, error) { return nil, nil }
	if command := os.Getenv("OFFLOAD_ENV_COMMAND"); command != "" {
		type result struct {
			vars []string
			err  error
		}
		done := make(chan result, 1)
		go func() { vars, err := localEnv(command, ws.Root); done <- result{vars, err} }()
		extraEnv = func() ([]string, error) { r := <-done; return r.vars, r.err }
	}
	// In a linked worktree .git is a file pointing elsewhere, so the shared git directory is sent
	// as .git instead, with the worktree's own HEAD and index on top.
	var gitOwn, gitShared string
	if git {
		if gitOwn, gitShared, err = ws.GitDirs(); err != nil {
			return err
		}
		if gitOwn == gitShared && gitOwn != filepath.Join(ws.Root, ".git") {
			return ui.Failf("--git works in regular clones and git worktrees; %s keeps its git directory elsewhere (a submodule?)", ws.Root)
		}
		env["OFFLOAD_GIT"] = "1"
	}
	worktree := git && gitOwn != gitShared

	if m, err = m.Connect(); err != nil {
		return err
	}
	remote := m.Backend.Workdir() + "/" + ws.ID
	env["OFFLOAD_ROOT"] = remote
	stage, err := stage()
	if err != nil {
		return err
	}
	defer os.RemoveAll(filepath.Dir(stage))
	// Send exactly what git sees: exclude what git ignores. On the machine, .gitignore patterns
	// still protect what it built itself (node_modules, .venv) from --delete.
	ignored, err := ws.IgnoredRules()
	if err != nil {
		return err
	}
	vars, err := extraEnv()
	if err != nil {
		return err
	}
	if len(vars) > 0 {
		if err := os.WriteFile(filepath.Join(stage, "env"), []byte(strings.Join(vars, "\n")+"\n"), 0o600); err != nil {
			return err
		}
		env["OFFLOAD_ENV_FILE"] = m.Backend.Workdir() + "/.offload/env" // the payload dir, below
	}
	excludes := filepath.Join(filepath.Dir(stage), "ignored")
	if err := os.WriteFile(excludes, []byte(ignored), 0o600); err != nil {
		return err
	}
	gitFilter := "--exclude=/.git"
	if git && !worktree {
		gitFilter = "--filter=- /.git/**/.gitignore"
	}
	// The payload lives beside the workspaces, not inside one, so a repo's own .offload/ can
	// neither replace it nor be replaced by it. Both syncs share the connection and run at once.
	payloadDir := m.Backend.Workdir() + "/.offload"
	env["OFFLOAD_PAYLOAD"] = payloadDir
	payloadSync := m.Rsync("-a", "--mkpath", "--delete", stage+"/", m.Destination()+":"+payloadDir+"/")
	payloadSync.Stdout, payloadSync.Stderr = os.Stderr, os.Stderr
	payloadDone := make(chan error, 1)
	go func() { payloadDone <- payloadSync.Run() }()
	sync := m.Rsync("-az", "--mkpath", "--delete", gitFilter, "--exclude-from="+excludes, "--filter=:-r .gitignore",
		ws.Root+"/", m.Destination()+":"+remote+"/")
	sync.Stdout, sync.Stderr = os.Stderr, os.Stderr
	gitDone := make(chan error, 1)
	go func() {
		if !worktree {
			gitDone <- nil
			return
		}
		// Objects and refs are compressed or tiny, so no -z. Excluded paths survive --delete, so the
		// worktree's HEAD and index can follow. Stale *.lock files would block git on the machine.
		dest := m.Destination() + ":" + remote + "/.git/"
		shared := m.Rsync("-a", "--mkpath", "--delete", "--exclude=/worktrees/", "--exclude=/HEAD", "--exclude=/index",
			"--exclude=*.lock", gitShared+"/", dest)
		own := m.Rsync("-a", "--ignore-missing-args", gitOwn+"/HEAD", gitOwn+"/index", dest)
		shared.Stderr, own.Stderr = os.Stderr, os.Stderr
		err := shared.Run()
		if err == nil {
			err = own.Run()
		}
		gitDone <- err
	}()
	if err := errors.Join(sync.Run(), <-payloadDone, <-gitDone); err != nil {
		return ui.Failf("sync to the machine failed; run `offload doctor` (rsync >= 3.2.3 is required)")
	}
	if v := pmVersion(); v != "" {
		env["OFFLOAD_PM"] = pm + "@" + v
	}
	env["OFFLOAD_PM_NAME"] = pm

	code, err := m.Run(env, append([]string{"bash", payloadDir + "/bootstrap.sh"}, command...))
	if err != nil {
		return err
	}
	if pull {
		if err := pullBack(m, ws, remote, excludes, code); err != nil {
			return err
		}
	}
	if code != 0 {
		return exitCode(code)
	}
	return nil
}

// pullBack brings back the files the command changed or created, except what git ignores
// (dependencies, build output). --update keeps anything edited here while the command ran.
func pullBack(m machine.Machine, ws workspace.Workspace, remote, localExcludes string, code int) error {
	// 125 and up means offload failed, the command was not found or was killed, or the connection
	// dropped: whatever is on the machine may be half written.
	if code >= 125 {
		ui.Log("not bringing files back: the command ended with %d", code)
		return nil
	}
	// What the machine built (node_modules, .venv) may not exist here, so ask git on the machine
	// too; rsync's own .gitignore reading gets '!' negations wrong.
	ignored, err := m.Output("cd " + sh.Quote([]string{remote}) + " && " + workspace.ListIgnored)
	if err != nil {
		return ui.Failf("could not list ignored files on the machine: %v", err)
	}
	remoteExcludes := localExcludes + ".remote"
	if err := os.WriteFile(remoteExcludes, []byte(workspace.ExcludeRules(ignored)), 0o600); err != nil {
		return err
	}
	// No symlinks pointing outside the tree, devices or special files; .git in any letter case,
	// since macOS folds case and a .GIT/ would land in .git/.
	back := m.Rsync("-rlpt", "--safe-links", "--update", "--itemize-changes", "--exclude=/.[gG][iI][tT]",
		"--exclude-from="+localExcludes, "--exclude-from="+remoteExcludes, m.Destination()+":"+remote+"/", ws.Root+"/")
	back.Stderr = os.Stderr
	out, err := back.Output()
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, ">f") {
			ui.Log("pulled %s", strings.SplitN(line, " ", 2)[1])
		}
	}
	if err != nil {
		if code == 0 {
			return ui.Failf("the command succeeded but bringing files back failed: %v", err)
		}
		ui.Log("bringing files back failed: %v", err)
	}
	return nil
}

// localEnv runs $OFFLOAD_ENV_COMMAND on the laptop, from the workspace root, and returns the
// KEY=VALUE lines it prints, for the machine's environment. It is how short-lived credentials
// that only the laptop can get (registry tokens, say) reach the machine. Blank and # lines are
// skipped. A repo's .offload.toml cannot set it: that would run the repo's code on the laptop.
func localEnv(command, dir string) ([]string, error) {
	cmd := exec.Command("bash", "-c", command)
	cmd.Dir, cmd.Stderr = dir, os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, ui.Failf("OFFLOAD_ENV_COMMAND failed: %v", err)
	}
	var vars []string
	for i, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if key, _, ok := strings.Cut(line, "="); !ok || key == "" || strings.ContainsAny(key, " \t") {
			// Not quoting the line: it may hold a secret.
			return nil, ui.Failf("OFFLOAD_ENV_COMMAND output line %d is not KEY=VALUE", i+1)
		}
		vars = append(vars, line)
	}
	return vars, nil
}

// background starts a command and returns a func that waits for its trimmed stdout ("" on error).
func background(name string, args ...string) func() string {
	cmd := exec.Command(name, args...)
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return func() string { return "" }
	}
	var result *string
	return func() string {
		if result == nil {
			b, _ := io.ReadAll(out)
			_ = cmd.Wait()
			s := strings.TrimSpace(string(b))
			result = &s
		}
		return *result
	}
}

// stage writes the payload directory as the machine should see it: the embedded payload plus the shims in
// $OFFLOAD_SHIMS. Each run gets its own copy, so parallel runs never trip over each other.
func stage() (string, error) {
	if err := os.MkdirAll(machine.StateDir(), 0o700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(machine.StateDir(), "stage-")
	if err != nil {
		return "", err
	}
	dir := filepath.Join(tmp, ".offload")
	if err := os.CopyFS(dir, payload.FS); err != nil {
		return "", err
	}
	for _, extra := range filepath.SplitList(os.Getenv("OFFLOAD_SHIMS")) {
		if extra == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(extra, "~/"); ok {
			home, _ := os.UserHomeDir()
			extra = filepath.Join(home, rest)
		}
		bin := filepath.Join(dir, "bin")
		entries, err := os.ReadDir(extra)
		if err != nil {
			return "", ui.Failf("OFFLOAD_SHIMS: %v", err)
		}
		for _, e := range entries {
			if err := copyFile(filepath.Join(extra, e.Name()), filepath.Join(bin, e.Name())); err != nil {
				return "", err
			}
		}
	}
	// embed drops the executable bit; the bootstrap puts bin/ first on PATH, so restore it.
	return dir, filepath.WalkDir(filepath.Join(dir, "bin"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			err = os.Chmod(p, 0o755)
		}
		return err
	})
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o755)
}

func forwardCmd() *cobra.Command {
	var t target
	cmd := &cobra.Command{
		Use:     "forward PORT...",
		Short:   "Open localhost:PORT here to localhost:PORT on the machine (private SSH tunnel)",
		Example: "  offload forward 3000 5173",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, ports []string) error {
			m, err := t.machine(workspace.Config{})
			if err != nil {
				return err
			}
			if m, err = m.Connect(); err != nil {
				return err
			}
			// Forwards live in the shared connection, not in this process: add them, hold a remote
			// session open so the idle timeout does not release the machine, and remove them on exit.
			var tunnels []string
			for _, p := range ports {
				if _, err := strconv.Atoi(p); err != nil {
					return ui.Failf("not a port: %s", p)
				}
				tunnels = append(tunnels, "-L", "127.0.0.1:"+p+":127.0.0.1:"+p)
			}
			ssh := m.SSH()
			control := func(op string) error {
				args := append(append(ssh[1:], "-O", op), append(tunnels, m.Destination())...)
				return exec.Command(ssh[0], args...).Run()
			}
			if control("forward") != nil {
				return ui.Failf("could not open the tunnel (is a port already in use here?)")
			}
			defer control("cancel")
			ui.Log("localhost:%s → '%s'. Ctrl-C closes.", strings.Join(ports, ","), m.Name)
			_, err = m.Run(nil, []string{"sleep", "infinity"})
			return err
		},
	}
	t.register(cmd)
	return cmd
}

func stopCmd() *cobra.Command {
	var t target
	var now bool
	cmd := &cobra.Command{
		Use:   "stop",
		Short: "Release the machine now instead of waiting for the idle timeout",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			m, err := t.machine(workspace.Config{})
			if err != nil {
				return err
			}
			return m.Stop(now)
		},
	}
	t.register(cmd)
	cmd.Flags().BoolVar(&now, "now", false, "do not wait for running commands")
	return cmd
}

func statusCmd() *cobra.Command {
	var t target
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Running machines and the account balance",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			m, err := t.machine(workspace.Config{})
			if err != nil {
				return err
			}
			ui.Log("this shell uses machine '%s'", m.Name)
			return m.Backend.Status()
		},
	}
	t.register(cmd)
	return cmd
}

func doctorCmd() *cobra.Command {
	var t target
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check that everything offload needs is installed and signed in",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			m, err := t.machine(workspace.Config{})
			if err != nil {
				return err
			}
			checks := []backend.Check{rsyncCheck()}
			_, sshErr := exec.LookPath("ssh")
			checks = append(checks, backend.Check{Passed: sshErr == nil, Label: "OpenSSH client", Fix: "install openssh"})
			checks = append(checks, m.Backend.Doctor()...)
			failed := 0
			for _, c := range checks {
				ui.Check(c.Passed, c.Label, c.Fix)
				if !c.Passed {
					failed++
				}
			}
			if failed > 0 {
				return exitCode(1)
			}
			return nil
		},
	}
	t.register(cmd)
	return cmd
}

var rsyncVersion = regexp.MustCompile(`version (\d+)\.(\d+)\.(\d+)`)

func rsyncCheck() backend.Check {
	out, _ := exec.Command("rsync", "--version").Output()
	m := rsyncVersion.FindStringSubmatch(string(out))
	fix := "install rsync >= 3.2.3 (macOS: brew install rsync)"
	if m == nil {
		return backend.Check{Label: "rsync missing", Fix: fix}
	}
	v := [3]int{}
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	ok := v[0] > 3 || v[0] == 3 && (v[1] > 2 || v[1] == 2 && v[2] >= 3)
	return backend.Check{Passed: ok, Label: fmt.Sprintf("rsync %d.%d.%d", v[0], v[1], v[2]), Fix: fix}
}

func skillCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "skill",
		Short: "Print the agent skill (SKILL.md) that teaches coding agents when and how to use offload",
		Args:  cobra.NoArgs,
		Run:   func(cmd *cobra.Command, _ []string) { fmt.Print(skill.Markdown) },
	}
}

// sessionFrom names the machine after the environment variable in $OFFLOAD_SESSION_FROM, e.g.
// an agent harness's thread id, so every thread gets its own machine without setting anything.
func sessionFrom() string {
	value := os.Getenv(os.Getenv("OFFLOAD_SESSION_FROM"))
	if value == "" {
		return ""
	}
	sum := sha1.Sum([]byte(value))
	return "s-" + hex.EncodeToString(sum[:4])
}

// loadUserDefaults applies ~/.config/offload/config.toml: OFFLOAD_* variables used as defaults,
// so the environment still wins, and for repoOverridable settings so does .offload.toml.
func loadUserDefaults() error {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	path := filepath.Join(dir, "offload", "config.toml")
	var defaults map[string]any
	if _, err := toml.DecodeFile(path, &defaults); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return ui.Failf("%s: %v", path, err)
	}
	for k, v := range defaults {
		if !strings.HasPrefix(k, "OFFLOAD_") {
			return ui.Failf("%s: %s is not an OFFLOAD_* variable", path, k)
		}
		switch v.(type) {
		case string, int64, float64, bool:
		default:
			return ui.Failf("%s: %s must be a string, number or boolean", path, k)
		}
		if slices.Contains(repoOverridable, k) {
			userDefaults[k] = fmt.Sprint(v)
		} else if _, set := os.LookupEnv(k); !set {
			os.Setenv(k, fmt.Sprint(v))
		}
	}
	return nil
}

func main() {
	if err := loadUserDefaults(); err != nil {
		ui.Error(err)
		os.Exit(125)
	}
	root := &cobra.Command{
		Use:   "offload",
		Short: "Run your repo's heavy commands on a disposable remote machine, as if they ran locally",
		Long: `offload sends test suites, typechecks and builds to a remote machine so your laptop stays
responsive, even with several coding agents working in parallel. Machines start on first use and
are released after a few idle minutes.`,
	}
	root.AddCommand(runCmd(), forwardCmd(), stopCmd(), statusCmd(), doctorCmd(), skillCmd())
	err := fang.Execute(context.Background(), root,
		fang.WithVersion(buildVersion()),
		fang.WithErrorHandler(func(w io.Writer, styles fang.Styles, err error) {
			var code exitCode
			if !errors.As(err, &code) {
				ui.Error(err)
			}
		}),
	)
	var code exitCode
	if errors.As(err, &code) {
		os.Exit(int(code))
	}
	if err != nil {
		os.Exit(125) // offload itself failed, as opposed to the command it ran
	}
}
