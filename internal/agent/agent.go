package agent

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"charm.land/fantasy"

	"scout/tools"
)

type sourceItem struct {
	Kind string
	Ref  string
	Note string
}

type sourceTracker struct {
	seen  map[string]sourceItem
	order []string
}

func newSourceTracker() *sourceTracker {
	return &sourceTracker{seen: map[string]sourceItem{}}
}

func (s *sourceTracker) add(kind string, ref string, note string) {
	kind = strings.TrimSpace(kind)
	ref = strings.TrimSpace(ref)
	note = strings.TrimSpace(note)
	if kind == "" || ref == "" {
		return
	}
	key := kind + "\x00" + ref
	if _, ok := s.seen[key]; ok {
		return
	}
	s.seen[key] = sourceItem{Kind: kind, Ref: ref, Note: note}
	s.order = append(s.order, key)
}

func (s *sourceTracker) render() string {
	if len(s.order) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Sources:\n")
	for _, k := range s.order {
		it := s.seen[k]
		if it.Note != "" {
			b.WriteString(fmt.Sprintf("- %s: %s (%s)\n", it.Kind, it.Ref, it.Note))
		} else {
			b.WriteString(fmt.Sprintf("- %s: %s\n", it.Kind, it.Ref))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func hasSourcesSection(text string) bool {
	low := strings.ToLower(text)
	return strings.Contains(low, "\nsources:\n") ||
		strings.Contains(low, "\n# sources") ||
		strings.Contains(low, "\n## sources") ||
		strings.HasPrefix(low, "sources:\n") ||
		strings.HasPrefix(low, "# sources") ||
		strings.HasPrefix(low, "## sources")
}

func appendSources(text string, sources string) string {
	text = strings.TrimSpace(text)
	sources = strings.TrimSpace(sources)
	if text == "" || sources == "" || hasSourcesSection(text) {
		return text
	}
	return text + "\n\n" + sources
}

type datePattern struct {
	re      *regexp.Regexp
	layouts []string
}

var sourceDatePatterns = []datePattern{
	{
		re:      regexp.MustCompile(`(?i)\b(?:last updated|updated|last modified|modified|published|posted|date)\b[^0-9A-Za-z]{0,6}([A-Za-z]{3,9} \d{1,2}, \d{4})`),
		layouts: []string{"January 2, 2006", "Jan 2, 2006"},
	},
	{
		re:      regexp.MustCompile(`(?i)\b(?:last updated|updated|last modified|modified|published|posted|date)\b[^0-9]{0,6}(\d{4}-\d{2}-\d{2})`),
		layouts: []string{"2006-01-02"},
	},
	{
		re:      regexp.MustCompile(`(?i)\b(?:last updated|updated|last modified|modified|published|posted|date)\b[^0-9A-Za-z]{0,6}(\d{1,2} [A-Za-z]{3,9} \d{4})`),
		layouts: []string{"2 January 2006", "2 Jan 2006"},
	},
}

func extractUpdatedDate(content string) string {
	for _, line := range strings.Split(content, "\n") {
		low := strings.ToLower(line)
		if !(strings.Contains(low, "updated") ||
			strings.Contains(low, "published") ||
			strings.Contains(low, "posted") ||
			strings.Contains(low, "modified") ||
			strings.Contains(low, "date")) {
			continue
		}
		if date := parseDateFromLine(line); date != "" {
			return date
		}
	}
	return ""
}

func parseDateFromLine(line string) string {
	for _, pattern := range sourceDatePatterns {
		matches := pattern.re.FindStringSubmatch(line)
		if len(matches) < 2 {
			continue
		}
		raw := strings.TrimSpace(matches[1])
		for _, layout := range pattern.layouts {
			t, err := time.Parse(layout, raw)
			if err == nil {
				return t.UTC().Format("2006-01-02")
			}
		}
	}
	return ""
}

func sourceConfidenceNote(content string, now time.Time) string {
	found := now.UTC().Format("2006-01-02")
	updated := extractUpdatedDate(content)
	if updated == "" {
		updated = "unknown"
	}
	return fmt.Sprintf("found %s; updated %s", found, updated)
}

type WebSearchArgs struct {
	Query string `json:"query"`
}

type WebScrapeArgs struct {
	URL string `json:"url"`
}

type ListFilesArgs struct {
	Path          string `json:"path"`
	Recursive     bool   `json:"recursive"`
	IncludeHidden bool   `json:"include_hidden"`
	MaxEntries    int    `json:"max_entries"`
}

type ReadFileArgs struct {
	Path     string `json:"path"`
	MaxBytes int    `json:"max_bytes"`
}

type SearchFilesArgs struct {
	Query         string `json:"query"`
	Path          string `json:"path"`
	Regex         *bool  `json:"regex"`
	CaseSensitive bool   `json:"case_sensitive"`
	IncludeHidden bool   `json:"include_hidden"`
	Glob          string `json:"glob"`
	MaxMatches    int    `json:"max_matches"`
	MaxBytes      int    `json:"max_bytes"`
}

type Result struct {
	Text string
}

const (
	maxPriorOutputRunes = 12_000
	maxPriorTotalRunes  = 60_000
	maxToolOutputRunes  = 80_000
)

func RunTask(
	ctx context.Context,
	lm fantasy.LanguageModel,
	workDir string,
	goal string,
	taskPrompt string,
	prior map[string]string,
	jinaToken string,
	report func(Event),
) (Result, error) {
	if lm == nil {
		return Result{}, fmt.Errorf("language model is nil")
	}
	if strings.TrimSpace(workDir) == "" {
		if wd, err := os.Getwd(); err == nil {
			workDir = wd
		} else {
			workDir = "."
		}
	}

	system := strings.TrimSpace(`
		You are an execution agent in a coding-agent POC.
		You complete the task you are given. If you need external context, you may use tools.
		When you have enough information, respond with the task result in plain text.

Output rules (important):
- Do NOT include internal planning, chain-of-thought, checklists, or "next steps".
- Do NOT output task lists with markers like "□", "▸", "->", or numbered execution plans.
	- Only output the actual result the user needs for this task.
	- Source attribution: do not invent sources; when you rely on tool-provided info, mention where it came from (URL or file path). A Sources section may be appended automatically based on tool usage.

	When the user asks about this repository/codebase, do not answer generically.
	First inspect the local project using search_files (preferred), list_files, and read_file to find the relevant code, then answer based on what you found.
	Use the minimal number of tool calls and read the smallest relevant files/sections.
	Tools:
	- list_files: list files/directories under the current working directory (paths are relative).
	- read_file: read a file under the current working directory (paths are relative).
	- search_files: search within files under the current working directory (paths are relative).
	Important:
	- "Prior task outputs" are included inline in the user message. Task IDs like "t1_..." are NOT filenames.
	- Do NOT call list_files/read_file/search_files with a task id; use the provided prior output text instead.

	Safety:
	- Never try to access paths outside the current working directory.
	`)

	var priorBlock strings.Builder
	if len(prior) > 0 {
		priorBlock.WriteString("Prior task outputs:\n")
		keys := make([]string, 0, len(prior))
		for k := range prior {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		totalRunes := 0
		for _, k := range keys {
			out := strings.TrimSpace(prior[k])
			if out == "" {
				continue
			}
			out = truncateRunesWithNote(out, maxPriorOutputRunes, "prior output "+k)
			outRunes := len([]rune(out))
			if maxPriorTotalRunes > 0 && totalRunes+outRunes > maxPriorTotalRunes {
				priorBlock.WriteString("- [TRUNCATED: remaining prior outputs omitted]\n")
				break
			}
			priorBlock.WriteString(fmt.Sprintf("- %s:\n%s\n\n", k, out))
			totalRunes += outRunes
		}
	}

	user := strings.TrimSpace(fmt.Sprintf(
		"Working directory:\n%s\n\nOverall goal:\n%s\n\nTask:\n%s\n\n%s",
		strings.TrimSpace(workDir),
		strings.TrimSpace(goal),
		strings.TrimSpace(taskPrompt),
		strings.TrimSpace(priorBlock.String()),
	))

	sources := newSourceTracker()

	toolSearch := fantasy.NewAgentTool("web_search", "Search the web (via Jina) for relevant documents and summaries.", func(ctx context.Context, input WebSearchArgs, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		sources.add("web_search", input.Query, "query")
		out, err := tools.WebSearchWithToken(ctx, input.Query, jinaToken)
		if err != nil {
			return fantasy.NewTextErrorResponse(fmt.Sprintf("ERROR: %v", err)), nil
		}
		out = truncateRunesWithNote(out, maxToolOutputRunes, "web_search output")
		return fantasy.NewTextResponse(out), nil
	})

	toolScrape := fantasy.NewAgentTool("web_scrape", "Fetch a URL (via Jina reader) and return cleaned content.", func(ctx context.Context, input WebScrapeArgs, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		out, err := tools.WebScrapeWithToken(ctx, input.URL, jinaToken)
		if err != nil {
			sources.add("url", input.URL, "fetch error")
			return fantasy.NewTextErrorResponse(fmt.Sprintf("ERROR: %v", err)), nil
		}
		sources.add("url", input.URL, sourceConfidenceNote(out, time.Now()))
		out = truncateRunesWithNote(out, maxToolOutputRunes, "web_scrape output")
		return fantasy.NewTextResponse(out), nil
	})

	toolListFiles := fantasy.NewAgentTool("list_files", "List files/directories under the current working directory.", func(ctx context.Context, input ListFilesArgs, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		path := strings.TrimSpace(input.Path)
		if path == "" {
			path = "."
		}
		sources.add("list_files", path, "directory")
		out, err := tools.ListFiles(workDir, input.Path, input.Recursive, input.IncludeHidden, input.MaxEntries)
		if err != nil {
			return fantasy.NewTextErrorResponse(fmt.Sprintf("ERROR: %v", err)), nil
		}
		out = truncateRunesWithNote(out, maxToolOutputRunes, "list_files output")
		return fantasy.NewTextResponse(out), nil
	})

	toolReadFile := fantasy.NewAgentTool("read_file", "Read a UTF-8/text file under the current working directory.", func(ctx context.Context, input ReadFileArgs, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		sources.add("file", input.Path, "")
		out, err := tools.ReadFile(workDir, input.Path, input.MaxBytes)
		if err != nil {
			return fantasy.NewTextErrorResponse(fmt.Sprintf("ERROR: %v", err)), nil
		}
		out = truncateRunesWithNote(out, maxToolOutputRunes, "read_file output")
		return fantasy.NewTextResponse(out), nil
	})

	toolSearchFiles := fantasy.NewAgentTool("search_files", "Search within files under the current working directory. Prefer this to reading many files.", func(ctx context.Context, input SearchFilesArgs, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		path := strings.TrimSpace(input.Path)
		if path == "" {
			path = "."
		}
		sources.add("search_files", input.Query, "under "+path)
		regex := true
		if input.Regex != nil {
			regex = *input.Regex
		}
		out, err := tools.SearchFiles(ctx, workDir, tools.SearchOptions{
			Path:          input.Path,
			Query:         input.Query,
			Regex:         regex,
			CaseSensitive: input.CaseSensitive,
			IncludeHidden: input.IncludeHidden,
			Glob:          input.Glob,
			MaxMatches:    input.MaxMatches,
			MaxBytes:      input.MaxBytes,
		})
		if err != nil {
			return fantasy.NewTextErrorResponse(fmt.Sprintf("ERROR: %v", err)), nil
		}
		out = truncateRunesWithNote(out, maxToolOutputRunes, "search_files output")
		return fantasy.NewTextResponse(out), nil
	})

	const maxModelCalls = 16
	const maxToolCalls = 10
	toolsDisabled := false

	taskModel := lm.Model()

	agent := fantasy.NewAgent(
		lm,
		fantasy.WithSystemPrompt(system),
		fantasy.WithTools(toolSearch, toolScrape, toolListFiles, toolReadFile, toolSearchFiles),
	)

	call := fantasy.AgentStreamCall{
		Prompt:   user,
		StopWhen: []fantasy.StopCondition{fantasy.StepCountIs(maxModelCalls)},
		PrepareStep: func(ctx context.Context, options fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
			toolCallsSeen := countToolCalls(options.Steps)
			if !toolsDisabled && toolCallsSeen >= maxToolCalls {
				toolsDisabled = true
				if report != nil {
					report(Event{Kind: EventLLMResponse, TaskModel: taskModel, Message: "Tool budget exhausted; finalizing without more tool calls."})
				}
			}
			if toolsDisabled {
				msgs := append([]fantasy.Message{}, options.Messages...)
				msgs = append(msgs, fantasy.NewSystemMessage("Do not call tools anymore. Provide the best possible final answer now."))
				return ctx, fantasy.PrepareStepResult{Messages: msgs, DisableAllTools: true}, nil
			}
			return ctx, fantasy.PrepareStepResult{}, nil
		},
		OnStepStart: func(_ int) error {
			if report != nil {
				report(Event{Kind: EventLLMRequest, TaskModel: taskModel, Message: "Calling model…"})
			}
			return nil
		},
		OnStepFinish: func(step fantasy.StepResult) error {
			if report != nil {
				tc := len(step.Content.ToolCalls())
				if tc > 0 {
					report(Event{Kind: EventLLMResponse, TaskModel: taskModel, Message: fmt.Sprintf("Model requested %d tool call(s).", tc)})
				} else {
					report(Event{Kind: EventLLMResponse, TaskModel: taskModel, Message: "Model responded with final text."})
				}
			}
			return nil
		},
		OnToolCall: func(call fantasy.ToolCallContent) error {
			if report != nil {
				report(Event{
					Kind:          EventToolCall,
					TaskModel:     taskModel,
					ToolName:      call.ToolName,
					ToolArguments: call.Input,
				})
			}
			return nil
		},
		OnToolResult: func(result fantasy.ToolResultContent) error {
			if report == nil {
				return nil
			}
			toolBytes, toolErr := toolResultDetails(result)
			report(Event{
				Kind:      EventToolResult,
				TaskModel: taskModel,
				ToolName:  result.ToolName,
				ToolBytes: toolBytes,
				ToolError: toolErr,
			})
			return nil
		},
	}

	res, err := agent.Stream(ctx, call)
	if err != nil {
		return Result{}, fmt.Errorf("agent completion: %w", err)
	}
	text := strings.TrimSpace(responseText(res.Response.Content))
	text = appendSources(text, sources.render())
	return Result{Text: text}, nil
}

func truncateRunesWithNote(s string, maxRunes int, note string) string {
	if maxRunes <= 0 || s == "" {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	if strings.TrimSpace(note) == "" {
		note = "truncated"
	}
	head := string(r[:maxRunes])
	return head + "\n\n[TRUNCATED: " + note + " showing first " + strconv.Itoa(maxRunes) + " chars]"
}

func responseText(content fantasy.ResponseContent) string {
	var b strings.Builder
	for _, c := range content {
		if text, ok := fantasy.AsContentType[fantasy.TextContent](c); ok {
			b.WriteString(text.Text)
		}
	}
	return b.String()
}

func countToolCalls(steps []fantasy.StepResult) int {
	total := 0
	for _, step := range steps {
		total += len(step.Content.ToolCalls())
	}
	return total
}

func toolResultDetails(result fantasy.ToolResultContent) (bytes int, errMsg string) {
	switch out := result.Result.(type) {
	case fantasy.ToolResultOutputContentText:
		return len(out.Text), ""
	case fantasy.ToolResultOutputContentError:
		if out.Error != nil {
			return 0, out.Error.Error()
		}
		return 0, "tool error"
	case fantasy.ToolResultOutputContentMedia:
		return len(out.Data), ""
	default:
		if outText, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentText](result.Result); ok {
			return len(outText.Text), ""
		}
		if outErr, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentError](result.Result); ok {
			if outErr.Error != nil {
				return 0, outErr.Error.Error()
			}
			return 0, "tool error"
		}
		if outMedia, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentMedia](result.Result); ok {
			return len(outMedia.Data), ""
		}
	}
	return 0, ""
}
