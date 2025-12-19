package tools

import (
	"strings"
	"testing"
)

func TestReadFile_TaskIDHint(t *testing.T) {
	t.Parallel()

	_, err := ReadFile(t.TempDir(), "t1_case_studies_search", 1000)
	if err == nil {
		t.Fatalf("expected error")
	}
	if !strings.Contains(err.Error(), "hint: this looks like a task id") {
		t.Fatalf("expected task id hint in error, got: %v", err)
	}
}

func TestListFiles_TaskIDHint(t *testing.T) {
	t.Parallel()

	_, err := ListFiles(t.TempDir(), "t1_case_studies_search", false, false, 10)
	if err == nil {
		t.Fatalf("expected error")
	}
	if !strings.Contains(err.Error(), "hint: this looks like a task id") {
		t.Fatalf("expected task id hint in error, got: %v", err)
	}
}
