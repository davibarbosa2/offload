// Package workspace finds the tree a command runs in and how to install its dependencies.
package workspace

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

const ConfigFile = ".offload.toml"

// Config is the optional .offload.toml at the workspace root.
type Config struct {
	Backend string `toml:"backend"`
	VM      string `toml:"vm"`    // machine type, in the backend's syntax
	Setup   string `toml:"setup"` // install command, replacing the one detected from the lockfile
}

// tool is the package manager whose laptop version the machine mirrors ("" for none).
type setup struct{ lockfile, command, tool string }

// First match wins, searched from the current directory up to the workspace root.
var setups = []setup{
	{"pnpm-lock.yaml", "pnpm install --frozen-lockfile", "pnpm"},
	{"bun.lock", "bun install --frozen-lockfile", "bun"},
	{"bun.lockb", "bun install --frozen-lockfile", "bun"},
	{"yarn.lock", "corepack enable && yarn install", ""},
	{"package-lock.json", "npm ci", ""},
	{"uv.lock", "uv sync --frozen --all-extras", ""},
	{"poetry.lock", "pip install -q poetry && poetry install", ""},
	{"requirements.txt", "pip install -r requirements.txt", ""},
}

// Install says how to install dependencies on the machine.
type Install struct {
	Dir         string // relative to the workspace root, "" for the root
	Command     string
	Fingerprint string // changes with the lockfile or the command, so the machine reinstalls only then
	Tool        string // package manager to install at the laptop's version first, "" for none
}

type Workspace struct {
	Root   string
	Subdir string // cwd relative to Root, "" at the root
	ID     string // stable name for this tree on the machine
	Config Config
}

// At returns the git work tree containing cwd. Outside git there is no way to tell what is safe to
// send, so it refuses, and it never sends a whole home directory or filesystem.
func At(cwd string) (Workspace, error) {
	cwd, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return Workspace{}, err
	}
	out, err := exec.Command("git", "-C", cwd, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return Workspace{}, fmt.Errorf("%s is not inside a git work tree; offload sends the files git sees", cwd)
	}
	root := strings.TrimSpace(string(out))
	home, _ := os.UserHomeDir()
	if home, _ = filepath.EvalSymlinks(home); root == home || root == "/" {
		return Workspace{}, fmt.Errorf("the git work tree is %s; offload will not send a whole home directory or filesystem", root)
	}
	ws := Workspace{Root: root, Subdir: rel(root, cwd), ID: filepath.Base(root) + "-" + hash(root)[:8]}
	if _, err := toml.DecodeFile(filepath.Join(root, ConfigFile), &ws.Config); err != nil && !os.IsNotExist(err) {
		return ws, fmt.Errorf("%s: %w", ConfigFile, err)
	}
	return ws, nil
}

// Install finds the nearest lockfile between cwd and the root. nil means nothing to install.
func (ws Workspace) Install() *Install {
	for dir := filepath.Join(ws.Root, ws.Subdir); ; dir = filepath.Dir(dir) {
		for _, s := range setups {
			lock, err := os.ReadFile(filepath.Join(dir, s.lockfile))
			if err != nil {
				continue
			}
			command := s.command
			if ws.Config.Setup != "" {
				command = ws.Config.Setup
			}
			return &Install{rel(ws.Root, dir), command, hash(command + "\x00" + string(lock)), s.tool}
		}
		if dir == ws.Root || dir == filepath.Dir(dir) {
			break
		}
	}
	if ws.Config.Setup != "" {
		return &Install{"", ws.Config.Setup, hash(ws.Config.Setup), ""}
	}
	return nil
}

// GitDirs returns the work tree's own git directory and the repository's shared one, as
// absolute paths. They are the same in a regular clone and differ in a linked worktree
// (`git worktree add`), where HEAD and the index are the worktree's own and everything else
// (objects, refs, config) is shared.
func (ws Workspace) GitDirs() (own, common string, err error) {
	out, err := exec.Command("git", "-C", ws.Root, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir").Output()
	if err != nil {
		return "", "", fmt.Errorf("git rev-parse: %w", err)
	}
	dirs := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(dirs) != 2 {
		return "", "", fmt.Errorf("git rev-parse printed %q", out)
	}
	return dirs[0], dirs[1], nil
}

// IgnoredRules returns rsync exclude rules for every path git ignores, as git decides it
// (.gitignore with negations, .git/info/exclude, core.excludesFile). Tracked files are never in it.
func (ws Workspace) IgnoredRules() (string, error) {
	out, err := exec.Command("git", "-C", ws.Root, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z").Output()
	if err != nil {
		return "", fmt.Errorf("git ls-files: %w", err)
	}
	return ExcludeRules(out), nil
}

// ListIgnored is a shell command that prints, NUL-separated, the paths git would ignore in the
// current folder, using only its .gitignore files. It needs no .git, so it works on the machine.
const ListIgnored = `GIT_DIR=$(mktemp -d) && export GIT_DIR GIT_WORK_TREE=. && git init -q && ` +
	`git ls-files --others --ignored --exclude-standard --directory -z; rm -rf "$GIT_DIR"`

// ExcludeRules turns NUL-separated paths from `git ls-files -z` into anchored rsync excludes.
func ExcludeRules(paths []byte) string {
	var rules strings.Builder
	for _, path := range strings.Split(string(paths), "\x00") {
		if path == "" || strings.Contains(path, "\n") {
			continue
		}
		rules.WriteString("- /" + escapeWildcards.Replace(path) + "\n")
	}
	return rules.String()
}

// rsync treats * ? [ in a pattern as wildcards; ignored paths must match literally.
var escapeWildcards = strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`)

// UsesNode reports whether a package.json sits between cwd and the root.
func (ws Workspace) UsesNode() bool {
	for dir := filepath.Join(ws.Root, ws.Subdir); ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "package.json")); err == nil {
			return true
		}
		if dir == ws.Root || dir == filepath.Dir(dir) {
			return false
		}
	}
}

func rel(root, path string) string {
	r, _ := filepath.Rel(root, path)
	if r == "." {
		return ""
	}
	return filepath.ToSlash(r)
}

func hash(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}
