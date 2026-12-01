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

	if ws.Subdir != "packages/web" || in.Dir != "" || in.Command != "pnpm install --frozen-lockfile" || !ws.UsesNode() {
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

func TestOutsideGitTheCwdIsTheRoot(t *testing.T) {
	dir := t.TempDir()
	ws := at(t, dir)
	real, _ := filepath.EvalSymlinks(dir)

	if ws.Root != real || !strings.HasPrefix(ws.ID, filepath.Base(dir)+"-") {
		t.Fatalf("root=%q id=%q", ws.Root, ws.ID)
	}
}
