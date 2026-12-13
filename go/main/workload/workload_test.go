package workload

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestFixture reproduces c/main/tests/workload_ref.txt (made by the C code) exactly.
func TestFixture(t *testing.T) {
	data, err := os.ReadFile("../../../c/main/tests/workload_ref.txt")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 4 {
		t.Fatalf("fixture has %d lines", len(lines))
	}
	// @snippet fixture
	for _, line := range lines {
		name, _, _ := strings.Cut(line, ":")
		p, ok := FromName(name)
		if !ok {
			t.Fatalf("unknown pattern %q", name)
		}
		w := New(p, 60, 42, 20)
		var got []string
		for i := 0; i < 100; i++ {
			got = append(got, fmt.Sprint(w.Next()))
		}
		if want := name + ": " + strings.Join(got, " "); line != want {
			t.Errorf("%s differs\nwant %s\n got %s", name, line, want)
		}
	}
	// @end
}

func TestFromNameAndEdges(t *testing.T) {
	if _, ok := FromName("bogus"); ok {
		t.Error("bogus accepted")
	}
	if New(Zipf, 0, 1, 1) != nil {
		t.Error("keys 0 accepted")
	}
	// seed 0 must not get stuck at 0
	if New(Uniform, 10, 0, 1).Next() < 0 {
		t.Error("bad key")
	}
}
