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
