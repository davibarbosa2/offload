// Package colab runs machines on Google Colab through the official `colab` CLI (google-colab-cli).
//
// `colab ssh --proxy-mode --rm` is the ProxyCommand: it bridges SSH over Colab's WebSocket and
// stops the VM when the bridge closes, which is the release-on-disconnect offload relies on.
// SSH needs a paid plan with a positive compute-unit balance (Colab FAQ).
package colab

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/davibarbosa2/offload/internal/backend"
	"github.com/davibarbosa2/offload/internal/sh"
	"github.com/davibarbosa2/offload/internal/ui"
)

type Colab struct {
	max     int
	regions []string // Colab picks the region; retry until it lands in one of these prefixes
}

func New() *Colab {
	max, err := strconv.Atoi(os.Getenv("OFFLOAD_COLAB_MAX_VMS"))
	if err != nil {
		max = 5
	}
	return &Colab{max: max, regions: strings.Fields(os.Getenv("OFFLOAD_COLAB_REGIONS"))}
}

func (*Colab) Name() string                { return "colab" }
func (*Colab) Workdir() string             { return "/content/w" }
func (c *Colab) MaxMachines() int          { return c.max }
func (*Colab) Destination(_ string) string { return "root@colab" }
func (*Colab) Release(machine string) error {
	return exec.Command("colab", "stop", "-s", machine).Run()
}

var accelerator = regexp.MustCompile(`^[a-z0-9]+$`)

// Flags turns `cpu`, `high-mem`, `gpu:T4`, `tpu:v5e1`, or a `+` combination (`gpu:A100+high-mem`)
// into colab CLI flags.
func Flags(spec string) ([]string, error) {
	var out []string
	for _, part := range strings.Split(strings.ToLower(spec), "+") {
		kind, arg, _ := strings.Cut(part, ":")
		switch {
		case kind == "cpu" && arg == "":
		case kind == "high-mem" && arg == "":
			out = append(out, "--high-mem")
		case kind == "gpu" && accelerator.MatchString(arg):
			out = append(out, "--gpu", strings.ToUpper(arg))
		case kind == "tpu" && accelerator.MatchString(arg):
			out = append(out, "--tpu", arg)
		default:
			return nil, ui.Failf("unknown Colab VM type %q; use cpu, high-mem, gpu:<T4|L4|A100|H100>, tpu:<v5e1|v6e1>", spec)
		}
	}
	return out, nil
}

func (*Colab) Accelerated(spec string) bool {
	flags, _ := Flags(spec)
	return slices.Contains(flags, "--gpu") || slices.Contains(flags, "--tpu")
}

func (*Colab) SSHOptions(machine, spec string) ([]string, error) {
	flags, err := Flags(spec)
	if err != nil {
		return nil, err
	}
	proxy := append([]string{"colab", "ssh", "--proxy-mode", "--rm", "-s", machine}, flags...)
	return []string{"-o", "ProxyCommand=" + sh.Quote(proxy)}, nil
}

// The endpoint ends in -<region><zone>-<id>: m-hm-use1c0-…, gpu-l4-s-ass1a0-…, tpu-v5e1-s-r-usw4a0-…
var sessionLine = regexp.MustCompile(`(?m)^\[([^\]]+)\] \S*?-([a-z]+\d)[a-z]\d-[a-z0-9]+ `)

// sessions maps each running VM to its region (e.g. `use4`).
func sessions() (map[string]string, error) {
	out, err := exec.Command("colab", "sessions").CombinedOutput()
	if err != nil {
		return nil, ui.Failf("`colab sessions` failed; run `offload doctor`\n%s", strings.TrimSpace(string(out)))
	}
	return parseSessions(string(out)), nil
}

func parseSessions(out string) map[string]string {
	found := map[string]string{}
	for _, m := range sessionLine.FindAllStringSubmatch(out, -1) {
		found[m[1]] = m[2]
	}
	return found
}

func (*Colab) Running() ([]string, error) {
	s, err := sessions()
	names := make([]string, 0, len(s))
	for name := range s {
		names = append(names, name)
	}
	return names, err
}

func (c *Colab) Create(machine, spec string) error {
	flags, err := Flags(spec)
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		done := ui.Working("starting Colab VM '" + machine + "' (" + spec + ")")
		out, err := exec.Command("colab", append([]string{"new", "-s", machine}, flags...)...).CombinedOutput()
		done()
		if err != nil {
			if strings.Contains(string(out), "HTTP 503") {
				return fmt.Errorf("Colab has no VM to give right now (HTTP 503) for '%s': %w", machine, backend.ErrNoCapacity)
			}
			return ui.Failf("could not start Colab VM '%s':\n%s", machine, strings.TrimSpace(string(out)))
		}
		s, err := sessions()
		if err != nil {
			_ = c.Release(machine) // started but unreachable for offload: do not leave it billing
			return err
		}
		region := s[machine]
		if len(c.regions) == 0 || hasPrefix(region, c.regions) {
			return nil
		}
		if attempt == 3 {
			ui.Log("VM '%s' stayed in %s; no slot in %s", machine, region, strings.Join(c.regions, ", "))
			return nil
		}
		ui.Log("VM '%s' landed in %s; retrying for %s", machine, region, strings.Join(c.regions, ", "))
		_ = c.Release(machine)
	}
}

func (*Colab) Status() error {
	s, err := sessions()
	if err != nil {
		return err
	}
	for name, region := range s {
		os.Stdout.WriteString(name + "\t" + region + "\n")
	}
	usage := exec.Command("colab", "usage")
	usage.Stdout, usage.Stderr = os.Stdout, os.Stderr
	return usage.Run()
}

var balanceLine = regexp.MustCompile(`balance:\s*([\d.]+)`)

func (*Colab) Doctor() []backend.Check {
	if _, err := exec.LookPath("colab"); err != nil {
		return []backend.Check{{Label: "colab CLI", Fix: "uv tool install google-colab-cli"}}
	}
	home, _ := os.UserHomeDir()
	key := false
	for _, k := range []string{"id_ed25519.pub", "id_ecdsa.pub"} {
		if _, err := os.Stat(filepath.Join(home, ".ssh", k)); err == nil {
			key = true
		}
	}
	out, err := exec.Command("colab", "usage").Output()
	balance := balanceLine.FindStringSubmatch(string(out))
	units, label := 0.0, "unknown"
	if balance != nil {
		units, _ = strconv.ParseFloat(balance[1], 64)
		label = balance[1]
	}
	return []backend.Check{
		{Passed: key, Label: "SSH key for `colab ssh`", Fix: "ssh-keygen -t ed25519"},
		{Passed: err == nil, Label: "signed in to Colab", Fix: "run `colab sessions` once to sign in"},
		{Passed: units > 0, Label: "Colab compute units: " + label, Fix: "SSH needs a paid plan with a positive balance: https://colab.research.google.com/signup"},
	}
}

func hasPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
