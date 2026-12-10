package colab

import (
	"slices"
	"testing"
)

func TestFlags(t *testing.T) {
	for spec, want := range map[string][]string{
		"cpu":               nil,
		"high-mem":          {"--high-mem"},
		"gpu:t4":            {"--gpu", "T4"},
		"gpu:A100+high-mem": {"--gpu", "A100", "--high-mem"},
		"tpu:v5e1":          {"--tpu", "v5e1"},
	} {
		got, err := Flags(spec)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("Flags(%q) = %v, %v; want %v", spec, got, err, want)
		}
	}
	for _, bad := range []string{"gpu", "huge", "cpu:2", "tpu:v5e1; touch pwned", "gpu:$(touch pwned)", "tpu:a b"} {
		if _, err := Flags(bad); err == nil {
			t.Errorf("Flags(%q) accepted", bad)
		}
	}
}

func TestSessionRegions(t *testing.T) {
	out := `[offload-cpu] m-hm-use1c0-abc123 | Hardware: CPU | Shape: High-RAM | Variant: DEFAULT
[offload-gpu] gpu-l4-s-ass1a0-def456 | Hardware: L4 | Shape: Standard | Variant: GPU
[offload-tpu] tpu-v5e1-s-r-usw4a0-ghi789 | Hardware: V5E1 | Shape: Standard | Variant: TPU
`
	got := parseSessions(out)
	for name, want := range map[string]string{"offload-cpu": "use1", "offload-gpu": "ass1", "offload-tpu": "usw4"} {
		if got[name] != want {
			t.Errorf("region of %s = %q; want %q", name, got[name], want)
		}
	}
}
