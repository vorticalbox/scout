package orchestrator

import "testing"

func TestValidateExpandedTasks_MaxNewTasks(t *testing.T) {
	t.Parallel()

	agents := []AgentOption{
		{Provider: "openai", Model: "gpt-4.1-mini", BaseURL: "", Tier: "medium", Roles: []string{"orchestrator"}},
	}

	raw := `{"tasks":[
		{"id":"t100_a","summary":"A","prompt":"do a","agent":{"provider":"openai","model":"gpt-4.1-mini","base_url":""}},
		{"id":"t100_b","summary":"B","prompt":"do b","agent":{"provider":"openai","model":"gpt-4.1-mini","base_url":""}}
	]}`

	if _, err := validateExpandedTasks(raw, Plan{}, agents, 1); err == nil {
		t.Fatalf("expected error when expansion exceeds maxNewTasks")
	}
}
