package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func repo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := exec.Command("git", "init", "-q", dir).Run(); err != nil {
		t.Fatal(err)
	}
	return dir
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func at(t *testing.T, dir string) Workspace {
	t.Helper()
	ws, err := At(dir)
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

func TestMonorepoPackageInstallsFromRootLockfile(t *testing.T) {
	root := repo(t)
	write(t, filepath.Join(root, "pnpm-lock.yaml"), "lockfileVersion: 9\n")
	write(t, filepath.Join(root, "packages/web/package.json"), "{}")

	ws := at(t, filepath.Join(root, "packages/web"))
	in := ws.Install()

	if ws.Subdir != "packages/web" || in.Dir != "" || in.Command != "pnpm install --frozen-lockfile" || in.Tool != "pnpm" || !ws.UsesNode() {
		t.Fatalf("subdir=%q install=%+v node=%v", ws.Subdir, in, ws.UsesNode())
	}
}

func TestNearestLockfileWins(t *testing.T) {
	root := repo(t)
	write(t, filepath.Join(root, "uv.lock"), "")
	write(t, filepath.Join(root, "services/api/package-lock.json"), "{}")

	in := at(t, filepath.Join(root, "services/api")).Install()

	if in.Dir != "services/api" || in.Command != "npm ci" {
		t.Fatalf("install=%+v", in)
	}
}

func TestFingerprintFollowsLockfile(t *testing.T) {
	root := repo(t)
	write(t, filepath.Join(root, "uv.lock"), "a")
	before := at(t, root).Install().Fingerprint
	write(t, filepath.Join(root, "uv.lock"), "b")

	if at(t, root).Install().Fingerprint == before {
		t.Fatal("fingerprint did not change with the lockfile")
	}
}

func TestConfigOverridesInstallAndMachine(t *testing.T) {
	root := repo(t)
	write(t, filepath.Join(root, "requirements.txt"), "")
	write(t, filepath.Join(root, ConfigFile), "setup = \"make deps\"\nvm = \"high-mem\"\n")

	ws := at(t, root)

	if ws.Install().Command != "make deps" || ws.Config.VM != "high-mem" {
		t.Fatalf("install=%+v config=%+v", ws.Install(), ws.Config)
	}
}

func TestNoLockfileNoInstall(t *testing.T) {
	if in := at(t, repo(t)).Install(); in != nil {
		t.Fatalf("install=%+v", in)
	}
}

func TestRefusesOutsideGit(t *testing.T) {
	if _, err := At(t.TempDir()); err == nil || !strings.Contains(err.Error(), "not inside a git work tree") {
		t.Fatalf("err = %v", err)
	}
}

func TestRefusesHomeDirectoryRepo(t *testing.T) {
	home := repo(t)
	t.Setenv("HOME", home)
	if _, err := At(home); err == nil || !strings.Contains(err.Error(), "whole home directory") {
		t.Fatalf("err = %v", err)
	}
}

func TestIgnoredRulesFollowGit(t *testing.T) {
	root := repo(t)
	write(t, filepath.Join(root, ".gitignore"), ".yarn/*\n!.yarn/releases\nnode_modules/\nlog*\n")
	write(t, filepath.Join(root, ".git/info/exclude"), ".env\n")
	for _, f := range []string{".yarn/cache/big", ".yarn/releases/yarn.cjs", "node_modules/x/i.js", ".env", "log*1", "app.js"} {
		write(t, filepath.Join(root, f), "x")
	}

	rules, err := at(t, root).IgnoredRules()

	want := "- /.env\n- /.yarn/cache/\n- /log\\*1\n- /node_modules/\n"
	if err != nil || rules != want {
		t.Fatalf("rules = %q, %v; want %q", rules, err, want)
	}
}

func TestBunProjectMirrorsBun(t *testing.T) {
	root := repo(t)
	write(t, filepath.Join(root, "bun.lock"), "{}")

	if in := at(t, root).Install(); in.Tool != "bun" {
		t.Fatalf("install=%+v", in)
	}
}

func TestListIgnoredHonorsNegationsWithoutAGitDir(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, ".gitignore"), "dist/*\n!dist/keep.txt\nnode_modules/\n")
	for _, f := range []string{"dist/keep.txt", "dist/bundle.js", "node_modules/x/a.js", "src.js"} {
		write(t, filepath.Join(dir, f), "x")
	}
	cmd := exec.Command("sh", "-c", ListIgnored)
	cmd.Dir = dir
	out, err := cmd.Output()

	if rules := ExcludeRules(out); err != nil || rules != "- /dist/bundle.js\n- /node_modules/\n" {
		t.Fatalf("rules = %q, %v", rules, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		t.Fatal("left a .git behind")
	}
}

func TestGitDirsOfAWorktreePointToTheSharedRepository(t *testing.T) {
	root := repo(t)
	for _, args := range [][]string{
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
		{"worktree", "add", "-q", filepath.Join(root, "wt")},
	} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	root, _ = filepath.EvalSymlinks(root)

	own, shared, err := at(t, filepath.Join(root, "wt")).GitDirs()
	if err != nil || shared != filepath.Join(root, ".git") || own != filepath.Join(root, ".git/worktrees/wt") {
		t.Fatalf("own=%q shared=%q err=%v", own, shared, err)
	}
	own, shared, _ = at(t, root).GitDirs()
	if own != shared {
		t.Fatalf("clone: own=%q shared=%q", own, shared)
	}
}
