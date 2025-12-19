package agent

import "testing"

func TestSourceTracker_DedupAndOrder(t *testing.T) {
	t.Parallel()

	s := newSourceTracker()
	s.add("url", "https://example.com/a", "")
	s.add("url", "https://example.com/a", "ignored")
	s.add("file", "internal/tui/model.go", "")

	got := s.render()
	want := "Sources:\n- url: https://example.com/a\n- file: internal/tui/model.go"
	if got != want {
		t.Fatalf("render = %q; want %q", got, want)
	}
}

func TestAppendSources_SkipsIfAlreadyPresent(t *testing.T) {
	t.Parallel()

	out := appendSources("Hello\n\nSources:\n- url: x", "Sources:\n- url: y")
	if out != "Hello\n\nSources:\n- url: x" {
		t.Fatalf("unexpected output: %q", out)
	}
}

func TestAppendSources_Appends(t *testing.T) {
	t.Parallel()

	out := appendSources("Hello", "Sources:\n- url: x")
	if out != "Hello\n\nSources:\n- url: x" {
		t.Fatalf("unexpected output: %q", out)
	}
}
