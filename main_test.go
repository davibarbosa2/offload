package main

import (
	"strings"
	"testing"

	"github.com/davibarbosa2/offload/internal/workspace"
)

func spec(t *testing.T, flag string, repo workspace.Config, user, env string) (string, error) {
	t.Helper()
	t.Setenv("OFFLOAD_VM", env)
	userDefaults = map[string]string{"OFFLOAD_VM": user}
	t.Cleanup(func() { userDefaults = map[string]string{} })
	m, err := (&target{vm: flag}).machine(repo)
	return m.Spec, err
}

func TestRepoConfigBeatsUserDefaults(t *testing.T) {
	if got, err := spec(t, "", workspace.Config{VM: "cpu"}, "high-mem", ""); got != "cpu" || err != nil {
		t.Fatalf("got %q, %v", got, err)
	}
	if got, _ := spec(t, "", workspace.Config{}, "high-mem", ""); got != "high-mem" {
		t.Fatalf("user default ignored: %q", got)
	}
}

func TestEnvironmentAndFlagBeatRepoConfig(t *testing.T) {
	if got, _ := spec(t, "", workspace.Config{VM: "cpu"}, "", "high-mem"); got != "high-mem" {
		t.Fatalf("env: %q", got)
	}
	if got, _ := spec(t, "gpu:T4", workspace.Config{VM: "cpu"}, "", "high-mem"); got != "gpu:T4" {
		t.Fatalf("flag: %q", got)
	}
}

func TestRepoConfigCannotPickAGPU(t *testing.T) {
	if _, err := spec(t, "", workspace.Config{VM: "gpu:H100+high-mem"}, "", ""); err == nil || !strings.Contains(err.Error(), "bill far more") {
		t.Fatalf("err = %v", err)
	}
	if got, err := spec(t, "", workspace.Config{}, "gpu:T4", ""); got != "gpu:T4" || err != nil {
		t.Fatalf("user GPU default: %q, %v", got, err)
	}
}

func TestLocalEnvKeepsKeyValueLines(t *testing.T) {
	vars, err := localEnv(`printf '# token\n\nA=1\nnpm_config_//host/npm/x/:_authToken=a=b\n'`, t.TempDir())

	if err != nil || len(vars) != 2 || vars[0] != "A=1" || vars[1] != "npm_config_//host/npm/x/:_authToken=a=b" {
		t.Fatalf("vars=%q err=%v", vars, err)
	}
}

func TestLocalEnvRejectsOtherOutputWithoutEchoingIt(t *testing.T) {
	_, err := localEnv(`echo A=1; echo secret-value`, t.TempDir())

	if err == nil || !strings.Contains(err.Error(), "line 2") || strings.Contains(err.Error(), "secret-value") {
		t.Fatalf("err = %v", err)
	}
}

func TestLocalEnvFailsWhenTheCommandFails(t *testing.T) {
	if _, err := localEnv(`exit 3`, t.TempDir()); err == nil || !strings.Contains(err.Error(), "OFFLOAD_ENV_COMMAND failed") {
		t.Fatalf("err = %v", err)
	}
}
