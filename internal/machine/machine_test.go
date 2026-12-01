package machine

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestQuoteRoundTripsThroughTheShell(t *testing.T) {
	words := []string{"printf", "%s|", "plain", "two words", "it's", "$HOME", "a\"b", "", "*", "x;y"}
	out, err := exec.Command("sh", "-c", Quote(words)).Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "|"), "|")
	if !slices.Equal(got, words[2:]) {
		t.Fatalf("got %q", got)
	}
}
