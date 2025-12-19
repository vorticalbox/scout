package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/shared"
)

type Plan struct {
	Title string `json:"title"`
	Tasks []Task `json:"tasks"`
}

type Task struct {
	ID        string   `json:"id"`
	Summary   string   `json:"summary"`
	Agent     AgentRef `json:"agent"`
	Prompt    string   `json:"prompt"`
	DependsOn []string `json:"depends_on,omitempty"`
}

// AgentRef is the minimal routing reference returned in tasks.
type AgentRef struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	BaseURL  string `json:"base_url,omitempty"`
}

// AgentOption is the richer metadata we provide to the orchestrator for selection.
type AgentOption struct {
	Provider string   `json:"provider"`
	Model    string   `json:"model"`
	BaseURL  string   `json:"base_url,omitempty"`
	Tier     string   `json:"tier,omitempty"`  // small|medium|large
	Roles    []string `json:"roles,omitempty"` // e.g. search, scrape, summary, title
}

const (
	// Safety/UI limits: keep plans bounded so the TUI layout stays stable and we
	// don't schedule hundreds of tiny tasks if the model ignores instructions.
	maxPlanTasks = 40
)

func MakePlan(ctx context.Context, client *openai.Client, model string, agents []AgentOption, userGoal string) (Plan, error) {
	availableJSON, _ := json.Marshal(agents)

	system := strings.TrimSpace(`
You are an orchestrator model for an AI agent.
You do not execute tasks. You produce a task plan and assign each task to ONE of the available agent models.

Rules:
- Output MUST be valid JSON (no markdown).
- Keep tasks small, atomic, actionable, and ordered.
- Prefer the smallest reasonable tasks over bundling. If a task prompt would contain "and", split it.
- Aim for ~3-8 tasks for non-trivial goals.
- Hard limit: NEVER output more than 40 tasks total. If you would exceed the limit, merge/re-scope tasks.
- Choose an agent from the provided list exactly (match provider+model+base_url).
- If the goal is simple, produce 1-2 tasks total.
- Use depends_on to express data dependencies between tasks. Tasks without depends_on may run concurrently.
- Only set depends_on when a task truly needs outputs from earlier tasks. Do NOT chain tasks by default.
- Maximize safe parallelism: if two research subproblems are independent, create separate tasks with empty depends_on.
- Pick agents based on roles and tier:
  - Prefer matching roles (supported roles: general, planning, search, scrape, summary, title, code, files).
  - Prefer the lowest tier that can do the job; reserve "large" for hard reasoning or long-context synthesis.
- Do NOT add "ask user for clarification" tasks; instead, pick reasonable defaults and note assumptions in prompts.

	Tooling available to execution agents:
	- Local repo tools: search_files, list_files, read_file (use these for questions about the current codebase; prefer search_files to avoid reading many files).
	- Web tools: web_search, web_scrape.
	- Task IDs like "t1_..." refer to plan tasks, not filenames; prior task outputs are passed inline, not saved as files.

	If the user asks about how this project works, ALWAYS include an early task that inspects the local repo with search_files/list_files/read_file and cites specific files in the output. Do not produce generic answers without reading code.

Task schema (all required unless noted):
- id (string, unique)
- summary (string)
- prompt (string)
- agent: { provider (string), model (string), base_url (string, optional) }
- depends_on (string[], optional)
`)

	user := fmt.Sprintf(
		"User goal:\n%s\n\nAvailable agents (JSON, includes tier+roles):\n%s\n\nReturn a JSON plan with fields: title, tasks[]. Each task: id, summary, agent (provider, model, base_url optional), prompt, depends_on (optional).\n\nImportant: in each task.agent you MUST ONLY include provider/model/base_url (do not include tier/roles).",
		strings.TrimSpace(userGoal),
		string(availableJSON),
	)

	resp, err := client.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{
		Model: shared.ChatModel(model),
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.SystemMessage(system),
			openai.UserMessage(user),
		},
		ResponseFormat: planResponseFormat(),
	})
	if err != nil {
		// Some model deployments may not support json_schema; fall back to json_object.
		rf := shared.NewResponseFormatJSONObjectParam()
		resp2, err2 := client.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{
			Model: shared.ChatModel(model),
			Messages: []openai.ChatCompletionMessageParamUnion{
				openai.SystemMessage(system),
				openai.UserMessage(user),
			},
			ResponseFormat: openai.ChatCompletionNewParamsResponseFormatUnion{OfJSONObject: &rf},
		})
		if err2 != nil {
			return Plan{}, fmt.Errorf("orchestrator completion (fallback): %w (first attempt: %v)", err2, err)
		}
		resp = resp2
	}
	if len(resp.Choices) == 0 {
		return Plan{}, fmt.Errorf("orchestrator returned no choices")
	}

	raw := strings.TrimSpace(resp.Choices[0].Message.Content)
	plan, err := parsePlanJSON(raw)
	if err != nil {
		return Plan{}, err
	}
	// If the model ignored the task cap, retry once with an explicit correction request.
	if len(plan.Tasks) > maxPlanTasks {
		correction := fmt.Sprintf("%s\n\nIMPORTANT: Your plan MUST have <= %d tasks total.", user, maxPlanTasks)
		resp2, err2 := client.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{
			Model: shared.ChatModel(model),
			Messages: []openai.ChatCompletionMessageParamUnion{
				openai.SystemMessage(system),
				openai.UserMessage(correction),
			},
			ResponseFormat: planResponseFormat(),
		})
		if err2 != nil {
			return Plan{}, fmt.Errorf("orchestrator produced too many tasks (%d > %d) and retry failed: %w", len(plan.Tasks), maxPlanTasks, err2)
		}
		if len(resp2.Choices) == 0 {
			return Plan{}, fmt.Errorf("orchestrator produced too many tasks (%d > %d) and retry returned no choices", len(plan.Tasks), maxPlanTasks)
		}
		raw2 := strings.TrimSpace(resp2.Choices[0].Message.Content)
		plan2, err2 := parsePlanJSON(raw2)
		if err2 != nil {
			return Plan{}, fmt.Errorf("orchestrator produced too many tasks (%d > %d) and retry parse failed: %w", len(plan.Tasks), maxPlanTasks, err2)
		}
		plan = plan2
	}
	if strings.TrimSpace(plan.Title) == "" {
		plan.Title = "Plan"
	}
	if len(plan.Tasks) == 0 {
		return Plan{}, fmt.Errorf("orchestrator produced empty tasks list")
	}
	if len(plan.Tasks) > maxPlanTasks {
		return Plan{}, fmt.Errorf("orchestrator produced %d tasks (max %d)", len(plan.Tasks), maxPlanTasks)
	}
	for i := range plan.Tasks {
		plan.Tasks[i].ID = strings.TrimSpace(plan.Tasks[i].ID)
		plan.Tasks[i].Summary = oneLine(strings.TrimSpace(plan.Tasks[i].Summary))
		plan.Tasks[i].Agent.Provider = strings.TrimSpace(plan.Tasks[i].Agent.Provider)
		plan.Tasks[i].Agent.Model = strings.TrimSpace(plan.Tasks[i].Agent.Model)
		plan.Tasks[i].Agent.BaseURL = strings.TrimSpace(plan.Tasks[i].Agent.BaseURL)
		plan.Tasks[i].Prompt = strings.TrimSpace(plan.Tasks[i].Prompt)
		if plan.Tasks[i].ID == "" || plan.Tasks[i].Summary == "" || plan.Tasks[i].Agent.Provider == "" || plan.Tasks[i].Agent.Model == "" || plan.Tasks[i].Prompt == "" {
			return Plan{}, fmt.Errorf("task %d missing required field(s)", i)
		}
		if !containsAgent(agents, plan.Tasks[i].Agent) {
			return Plan{}, fmt.Errorf("task %q picked unknown agent (provider=%q model=%q base_url=%q)", plan.Tasks[i].ID, plan.Tasks[i].Agent.Provider, plan.Tasks[i].Agent.Model, plan.Tasks[i].Agent.BaseURL)
		}
	}
	return plan, nil
}

func oneLine(s string) string {
	// Collapse all whitespace (including newlines/tabs) into single spaces.
	parts := strings.Fields(s)
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " ")
}

func containsAgent(agents []AgentOption, want AgentRef) bool {
	if strings.TrimSpace(want.BaseURL) == "" {
		// Allow the orchestrator to omit base_url; only accept if it uniquely identifies an agent.
		matches := 0
		for _, a := range agents {
			if a.Provider == want.Provider && a.Model == want.Model {
				matches++
			}
		}
		return matches == 1
	}

	for _, a := range agents {
		if a.Provider == want.Provider && a.Model == want.Model && a.BaseURL == want.BaseURL {
			return true
		}
	}
	return false
}

func parsePlanJSON(raw string) (Plan, error) {
	// First, try the expected schema.
	var plan Plan
	if err := json.Unmarshal([]byte(raw), &plan); err == nil {
		return plan, nil
	}

	// Some models (even in json_object mode) will serialize "tasks" as a JSON-encoded string.
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return Plan{}, fmt.Errorf("orchestrator JSON parse: %w\nraw:\n%s", err, raw)
	}

	var out Plan
	if t, ok := obj["title"].(string); ok {
		out.Title = t
	}

	tasksVal, ok := obj["tasks"]
	if !ok {
		return Plan{}, fmt.Errorf("orchestrator JSON parse: missing tasks\nraw:\n%s", raw)
	}

	switch tv := tasksVal.(type) {
	case string:
		// tasks is a string containing JSON.
		if err := json.Unmarshal([]byte(tv), &out.Tasks); err != nil {
			return Plan{}, fmt.Errorf("orchestrator JSON parse: tasks string decode: %w\nraw:\n%s", err, raw)
		}
	default:
		b, err := json.Marshal(tv)
		if err != nil {
			return Plan{}, fmt.Errorf("orchestrator JSON parse: tasks marshal: %w\nraw:\n%s", err, raw)
		}
		if err := json.Unmarshal(b, &out.Tasks); err != nil {
			return Plan{}, fmt.Errorf("orchestrator JSON parse: tasks decode: %w\nraw:\n%s", err, raw)
		}
	}

	return out, nil
}
