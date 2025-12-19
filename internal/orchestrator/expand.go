package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/shared"
)

type ExpandResult struct {
	Tasks []Task `json:"tasks"`
}

type expandAttemptError struct {
	raw string
	err error
}

func (e expandAttemptError) Error() string {
	if strings.TrimSpace(e.raw) == "" {
		return e.err.Error()
	}
	return fmt.Sprintf("%v\nraw:\n%s", e.err, e.raw)
}

// ExpandPlan asks the orchestrator model to append additional tasks if needed.
// It returns an empty slice when no additional tasks are required.
func ExpandPlan(ctx context.Context, client *openai.Client, model string, agents []AgentOption, goal string, plan Plan, results map[string]string, maxNewTasks int) ([]Task, error) {
	availableJSON, _ := json.Marshal(agents)
	planJSON, _ := json.Marshal(plan)

	if maxNewTasks <= 0 {
		return nil, fmt.Errorf("maxNewTasks must be > 0")
	}
	remaining := maxPlanTasks - len(plan.Tasks)
	if remaining < 0 {
		remaining = 0
	}
	if maxNewTasks > remaining {
		maxNewTasks = remaining
	}
	if maxNewTasks <= 0 {
		return []Task{}, nil
	}

	completed := map[string]string{}
	for _, t := range plan.Tasks {
		out := strings.TrimSpace(results[t.ID])
		if out == "" {
			continue
		}
		completed[t.ID] = out
	}
	completedJSON, _ := json.Marshal(completed)

	system := strings.TrimSpace(`
	You are an orchestrator model.
	You may propose additional tasks to append to the current plan if, based on the completed outputs, more work is required to satisfy the user goal.

	Rules:
	- Output MUST be valid JSON (no markdown).
	- Output schema: {"tasks":[ ... ]} where tasks use the same Task schema as planning.
	- If no additional tasks are needed, return {"tasks": []}.
	- Only add tasks when you are highly confident they are necessary to satisfy the user goal (do not add "nice-to-have" tasks).
	- Keep tasks small, atomic, and actionable.
	- IDs must be unique and MUST NOT conflict with existing task ids.
	- Hard limit for this expansion: return at most MAX_NEW_TASKS tasks.
	- Choose an agent from the provided list exactly (match provider+model+base_url).
	- Use depends_on to express dependencies; independent tasks may run concurrently.
	- Only set depends_on when necessary. Do NOT chain tasks by default; maximize safe parallelism.
	- Pick agents based on roles and tier:
  - Prefer matching roles (supported roles: general, planning, search, scrape, summary, title, code, files).
  - Prefer the lowest tier that can do the job; reserve "large" for hard reasoning or long-context synthesis.
- Do NOT add "ask user for clarification" tasks; instead, pick reasonable defaults and note assumptions in prompts.

	Tooling available to execution agents:
	- Local repo tools: search_files, list_files, read_file (prefer search_files).
	- Web tools: web_search, web_scrape.
	- Completed outputs are provided inline (by task id) and are not files; do NOT instruct agents to read task ids as paths.

	If the user asked about the project/codebase and prior outputs look generic or do not cite files, add a repo-inspection task that uses list_files/read_file and then a follow-up task to answer based on specific code locations.
	Before returning {"tasks": []}, perform a contradiction detection pass over completed outputs: if sources or results conflict in a way that could change the final answer, add tasks to resolve or verify those conflicts (e.g., extra reading, targeted search/scrape, or code inspection). Do not ignore contradictions.

	Task schema (all required unless noted):
	- id (string)
- summary (string)
- prompt (string)
- agent: { provider (string), model (string), base_url (string, optional) }
- depends_on (string[], optional)
	`)
	system = strings.ReplaceAll(system, "MAX_NEW_TASKS", fmt.Sprintf("%d", maxNewTasks))

	user := fmt.Sprintf(
		"User goal:\n%s\n\nAvailable agents (JSON, includes tier+roles):\n%s\n\nCurrent plan (JSON):\n%s\n\nCompleted outputs (JSON map from task id -> output text; values may contain Markdown and leading '-' characters):\n%s\n\nImportant: in each task.agent you MUST ONLY include provider/model/base_url (do not include tier/roles).",
		strings.TrimSpace(goal),
		string(availableJSON),
		string(planJSON),
		string(completedJSON),
	)

	raw, err := expandOnce(ctx, client, model, system, user)
	if err != nil {
		return nil, err
	}

	tasks, vErr := validateExpandedTasks(raw, plan, agents, maxNewTasks)
	if vErr == nil {
		return tasks, nil
	}

	// One repair attempt: ask the model to output corrected JSON only.
	repairSystem := strings.TrimSpace(`
You fix JSON outputs from an orchestrator model.
Return ONLY valid JSON matching the required schema. Do not add commentary.
If the original intent is unclear, return {"tasks": []}.
`)
	repairUser := fmt.Sprintf("Validation error:\n%s\n\nOriginal JSON:\n%s\n\nReturn corrected JSON.", vErr.Error(), raw)

	raw2, err := expandOnce(ctx, client, model, repairSystem, repairUser)
	if err != nil {
		return nil, err
	}
	tasks2, vErr2 := validateExpandedTasks(raw2, plan, agents, maxNewTasks)
	if vErr2 != nil {
		return nil, expandAttemptError{raw: raw2, err: vErr2}
	}
	return tasks2, nil
}

func expandOnce(ctx context.Context, client *openai.Client, model string, system string, user string) (string, error) {
	resp, err := client.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{
		Model: shared.ChatModel(model),
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.SystemMessage(system),
			openai.UserMessage(user),
		},
		ResponseFormat: expandResponseFormat(),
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
			return "", fmt.Errorf("expand completion: %w", err)
		}
		resp = resp2
	}
	if len(resp.Choices) == 0 {
		return "", fmt.Errorf("expand returned no choices")
	}
	return strings.TrimSpace(resp.Choices[0].Message.Content), nil
}

func validateExpandedTasks(raw string, plan Plan, agents []AgentOption, maxNewTasks int) ([]Task, error) {
	var out ExpandResult
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, expandAttemptError{raw: raw, err: fmt.Errorf("expand JSON parse: %w", err)}
	}

	if maxNewTasks > 0 && len(out.Tasks) > maxNewTasks {
		return nil, expandAttemptError{raw: raw, err: fmt.Errorf("expand returned %d new tasks (max %d for this expansion)", len(out.Tasks), maxNewTasks)}
	}
	if len(plan.Tasks)+len(out.Tasks) > maxPlanTasks {
		return nil, expandAttemptError{raw: raw, err: fmt.Errorf("expand would exceed max total tasks (%d existing + %d new > %d)", len(plan.Tasks), len(out.Tasks), maxPlanTasks)}
	}

	existing := map[string]struct{}{}
	for _, t := range plan.Tasks {
		existing[t.ID] = struct{}{}
	}

	for i := range out.Tasks {
		out.Tasks[i].ID = strings.TrimSpace(out.Tasks[i].ID)
		out.Tasks[i].Summary = oneLine(strings.TrimSpace(out.Tasks[i].Summary))
		out.Tasks[i].Prompt = strings.TrimSpace(out.Tasks[i].Prompt)
		out.Tasks[i].Agent.Provider = strings.TrimSpace(out.Tasks[i].Agent.Provider)
		out.Tasks[i].Agent.Model = strings.TrimSpace(out.Tasks[i].Agent.Model)
		out.Tasks[i].Agent.BaseURL = strings.TrimSpace(out.Tasks[i].Agent.BaseURL)

		if out.Tasks[i].ID == "" || out.Tasks[i].Summary == "" || out.Tasks[i].Prompt == "" || out.Tasks[i].Agent.Provider == "" || out.Tasks[i].Agent.Model == "" {
			return nil, expandAttemptError{raw: raw, err: fmt.Errorf("expand task %d missing required field(s)", i)}
		}
		if _, ok := existing[out.Tasks[i].ID]; ok {
			return nil, expandAttemptError{raw: raw, err: fmt.Errorf("expand produced duplicate task id %q", out.Tasks[i].ID)}
		}
		existing[out.Tasks[i].ID] = struct{}{}
		if !containsAgent(agents, out.Tasks[i].Agent) {
			return nil, expandAttemptError{raw: raw, err: fmt.Errorf("expand task %q picked unknown agent (provider=%q model=%q base_url=%q)", out.Tasks[i].ID, out.Tasks[i].Agent.Provider, out.Tasks[i].Agent.Model, out.Tasks[i].Agent.BaseURL)}
		}
	}
	return out.Tasks, nil
}
