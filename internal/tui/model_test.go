package tui

import (
	"strings"
	"testing"
)

func TestSanitizeRunTitle(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "   ", want: ""},
		{name: "single line", in: "Coke Versus Pepsi Objectively", want: "Coke Versus Pepsi Objectively"},
		{name: "keeps first line only", in: "Coke Versus Pepsi Objectively\nThere isn’t a single objective winner", want: "Coke Versus Pepsi Objectively"},
		{name: "strips plan prefix", in: "Plan: Coke Versus Pepsi Objectively", want: "Coke Versus Pepsi Objectively"},
		{name: "strips title prefix", in: "Title: Coke Versus Pepsi Objectively", want: "Coke Versus Pepsi Objectively"},
		{name: "limits words", in: "One two three four five six seven eight nine ten", want: "One two three four five six seven eight"},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := sanitizeRunTitle(tt.in); got != tt.want {
				t.Fatalf("sanitizeRunTitle(%q) = %q; want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestPrepareRunGoals(t *testing.T) {
	t.Parallel()

	m := &model{lastReport: "## Prior Report\n\nHello."}

	userGoal, runGoal, refining := m.prepareRunGoals("Tighten the conclusion")
	if !refining {
		t.Fatalf("expected refining=true")
	}
	if userGoal != "Tighten the conclusion" {
		t.Fatalf("userGoal = %q", userGoal)
	}
	if !strings.Contains(runGoal, "Previous report to refine") || !strings.Contains(runGoal, "Tighten the conclusion") {
		t.Fatalf("runGoal missing expected context: %q", runGoal)
	}

	userGoal, runGoal, refining = m.prepareRunGoals("/new Start fresh")
	if refining {
		t.Fatalf("expected refining=false for /new")
	}
	if userGoal != "Start fresh" || runGoal != "Start fresh" {
		t.Fatalf("unexpected /new mapping: userGoal=%q runGoal=%q", userGoal, runGoal)
	}
}
