package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/shared"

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
	client *openai.Client,
	model string,
	workDir string,
	goal string,
	taskPrompt string,
	prior map[string]string,
	jinaToken string,
	report func(Event),
) (Result, error) {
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

	messages := []openai.ChatCompletionMessageParamUnion{
		openai.SystemMessage(system),
		openai.UserMessage(user),
	}

	sources := newSourceTracker()

	toolSearch := openai.ChatCompletionToolUnionParam{
		OfFunction: &openai.ChatCompletionFunctionToolParam{
			Function: shared.FunctionDefinitionParam{
				Name:        "web_search",
				Description: param.NewOpt("Search the web (via Jina) for relevant documents and summaries."),
				Strict:      param.NewOpt(true),
				Parameters: shared.FunctionParameters{
					"type": "object",
					"properties": map[string]any{
						"query": map[string]any{"type": "string"},
					},
					"required":             []string{"query"},
					"additionalProperties": false,
				},
			},
		},
	}

	toolScrape := openai.ChatCompletionToolUnionParam{
		OfFunction: &openai.ChatCompletionFunctionToolParam{
			Function: shared.FunctionDefinitionParam{
				Name:        "web_scrape",
				Description: param.NewOpt("Fetch a URL (via Jina reader) and return cleaned content."),
				Strict:      param.NewOpt(true),
				Parameters: shared.FunctionParameters{
					"type": "object",
					"properties": map[string]any{
						"url": map[string]any{"type": "string"},
					},
					"required":             []string{"url"},
					"additionalProperties": false,
				},
			},
		},
	}

	toolListFiles := openai.ChatCompletionToolUnionParam{
		OfFunction: &openai.ChatCompletionFunctionToolParam{
			Function: shared.FunctionDefinitionParam{
				Name:        "list_files",
				Description: param.NewOpt("List files/directories under the current working directory."),
				// Strict schemas require "required" to include every property, which prevents optional args.
				Strict: param.NewOpt(false),
				Parameters: shared.FunctionParameters{
					"type": "object",
					"properties": map[string]any{
						"path":           map[string]any{"type": "string", "description": "Relative directory path to list (default: .)"},
						"recursive":      map[string]any{"type": "boolean", "description": "Recurse into subdirectories"},
						"include_hidden": map[string]any{"type": "boolean", "description": "Include dotfiles and dot-directories"},
						"max_entries":    map[string]any{"type": "integer", "description": "Maximum number of entries to return"},
					},
					"required":             []string{},
					"additionalProperties": false,
				},
			},
		},
	}

	toolReadFile := openai.ChatCompletionToolUnionParam{
		OfFunction: &openai.ChatCompletionFunctionToolParam{
			Function: shared.FunctionDefinitionParam{
				Name:        "read_file",
				Description: param.NewOpt("Read a UTF-8/text file under the current working directory."),
				// Keep optional max_bytes; strict schemas would require it to be mandatory.
				Strict: param.NewOpt(false),
				Parameters: shared.FunctionParameters{
					"type": "object",
					"properties": map[string]any{
						"path":      map[string]any{"type": "string", "description": "Relative file path to read"},
						"max_bytes": map[string]any{"type": "integer", "description": "Maximum bytes to return (default ~200k)"},
					},
					"required":             []string{"path"},
					"additionalProperties": false,
				},
			},
		},
	}

	toolSearchFiles := openai.ChatCompletionToolUnionParam{
		OfFunction: &openai.ChatCompletionFunctionToolParam{
			Function: shared.FunctionDefinitionParam{
				Name:        "search_files",
				Description: param.NewOpt("Search within files under the current working directory. Prefer this to reading many files."),
				// Optional args; keep non-strict.
				Strict: param.NewOpt(false),
				Parameters: shared.FunctionParameters{
					"type": "object",
					"properties": map[string]any{
						"query":          map[string]any{"type": "string", "description": "Search query (regex by default unless regex=false)"},
						"path":           map[string]any{"type": "string", "description": "Relative directory/file to search under (default: .)"},
						"regex":          map[string]any{"type": "boolean", "description": "Treat query as regex (default: true)"},
						"case_sensitive": map[string]any{"type": "boolean", "description": "Case-sensitive search (default: false)"},
						"include_hidden": map[string]any{"type": "boolean", "description": "Include dotfiles and dot-directories"},
						"glob":           map[string]any{"type": "string", "description": "Optional glob filter (ripgrep-style)"},
						"max_matches":    map[string]any{"type": "integer", "description": "Maximum match lines to return"},
						"max_bytes":      map[string]any{"type": "integer", "description": "Maximum bytes to return"},
					},
					"required":             []string{"query"},
					"additionalProperties": false,
				},
			},
		},
	}

	const maxModelCalls = 16
	const maxToolCalls = 10
	toolCallsSeen := 0
	toolsDisabled := false

	for i := 0; i < maxModelCalls; i++ {
		if !toolsDisabled && toolCallsSeen >= maxToolCalls {
			toolsDisabled = true
			if report != nil {
				report(Event{Kind: EventLLMResponse, TaskModel: model, Message: "Tool budget exhausted; finalizing without more tool calls."})
			}
			messages = append(messages, openai.SystemMessage("Do not call tools anymore. Provide the best possible final answer now."))
		}

		if report != nil {
			report(Event{Kind: EventLLMRequest, TaskModel: model, Message: "Calling model…"})
		}
		params := openai.ChatCompletionNewParams{
			Model:    shared.ChatModel(model),
			Messages: messages,
		}
		if !toolsDisabled {
			params.Tools = []openai.ChatCompletionToolUnionParam{toolSearch, toolScrape, toolListFiles, toolReadFile, toolSearchFiles}
		}

		resp, err := client.Chat.Completions.New(ctx, params)
		if err != nil {
			return Result{}, fmt.Errorf("agent completion: %w", err)
		}
		if len(resp.Choices) == 0 {
			return Result{}, fmt.Errorf("agent returned no choices")
		}

		msg := resp.Choices[0].Message
		messages = append(messages, msg.ToParam())
		if report != nil {
			tc := len(msg.ToolCalls)
			if tc > 0 {
				report(Event{Kind: EventLLMResponse, TaskModel: model, Message: fmt.Sprintf("Model requested %d tool call(s).", tc)})
			} else {
				report(Event{Kind: EventLLMResponse, TaskModel: model, Message: "Model responded with final text."})
			}
		}

		if len(msg.ToolCalls) == 0 {
			return Result{Text: strings.TrimSpace(msg.Content)}, nil
		}

		toolCallsSeen += len(msg.ToolCalls)
		for _, call := range msg.ToolCalls {
			variant, ok := call.AsAny().(openai.ChatCompletionMessageFunctionToolCall)
			if !ok {
				messages = append(messages, openai.ToolMessage("ERROR: only function tool calls are supported", call.ID))
				continue
			}

			if report != nil {
				report(Event{
					Kind:          EventToolCall,
					TaskModel:     model,
					ToolName:      variant.Function.Name,
					ToolArguments: variant.Function.Arguments,
				})
			}

			switch variant.Function.Name {
			case "web_search":
				var args WebSearchArgs
				if err := json.Unmarshal([]byte(variant.Function.Arguments), &args); err != nil {
					return Result{}, fmt.Errorf("web_search args parse: %w", err)
				}
				sources.add("web_search", args.Query, "query")
				out, err := tools.WebSearchWithToken(ctx, args.Query, jinaToken)
				if err != nil {
					if report != nil {
						report(Event{Kind: EventToolResult, TaskModel: model, ToolName: variant.Function.Name, ToolError: err.Error()})
					}
					out = fmt.Sprintf("ERROR: %v", err)
				} else if report != nil {
					report(Event{Kind: EventToolResult, TaskModel: model, ToolName: variant.Function.Name, ToolBytes: len(out)})
				}
				out = truncateRunesWithNote(out, maxToolOutputRunes, variant.Function.Name+" output")
				messages = append(messages, openai.ToolMessage(out, variant.ID))
			case "web_scrape":
				var args WebScrapeArgs
				if err := json.Unmarshal([]byte(variant.Function.Arguments), &args); err != nil {
					return Result{}, fmt.Errorf("web_scrape args parse: %w", err)
				}
				out, err := tools.WebScrapeWithToken(ctx, args.URL, jinaToken)
				if err != nil {
					if report != nil {
						report(Event{Kind: EventToolResult, TaskModel: model, ToolName: variant.Function.Name, ToolError: err.Error()})
					}
					sources.add("url", args.URL, "fetch error")
					out = fmt.Sprintf("ERROR: %v", err)
				} else if report != nil {
					report(Event{Kind: EventToolResult, TaskModel: model, ToolName: variant.Function.Name, ToolBytes: len(out)})
				}
				if err == nil {
					sources.add("url", args.URL, sourceConfidenceNote(out, time.Now()))
				}
				out = truncateRunesWithNote(out, maxToolOutputRunes, variant.Function.Name+" output")
				messages = append(messages, openai.ToolMessage(out, variant.ID))
			case "list_files":
				var args ListFilesArgs
				if err := json.Unmarshal([]byte(variant.Function.Arguments), &args); err != nil {
					return Result{}, fmt.Errorf("list_files args parse: %w", err)
				}
				path := strings.TrimSpace(args.Path)
				if path == "" {
					path = "."
				}
				sources.add("list_files", path, "directory")
				out, err := tools.ListFiles(workDir, args.Path, args.Recursive, args.IncludeHidden, args.MaxEntries)
				if err != nil {
					if report != nil {
						report(Event{Kind: EventToolResult, TaskModel: model, ToolName: variant.Function.Name, ToolError: err.Error()})
					}
					out = fmt.Sprintf("ERROR: %v", err)
				} else if report != nil {
					report(Event{Kind: EventToolResult, TaskModel: model, ToolName: variant.Function.Name, ToolBytes: len(out)})
				}
				out = truncateRunesWithNote(out, maxToolOutputRunes, variant.Function.Name+" output")
				messages = append(messages, openai.ToolMessage(out, variant.ID))
			case "read_file":
				var args ReadFileArgs
				if err := json.Unmarshal([]byte(variant.Function.Arguments), &args); err != nil {
					return Result{}, fmt.Errorf("read_file args parse: %w", err)
				}
				sources.add("file", args.Path, "")
				out, err := tools.ReadFile(workDir, args.Path, args.MaxBytes)
				if err != nil {
					if report != nil {
						report(Event{Kind: EventToolResult, TaskModel: model, ToolName: variant.Function.Name, ToolError: err.Error()})
					}
					out = fmt.Sprintf("ERROR: %v", err)
				} else if report != nil {
					report(Event{Kind: EventToolResult, TaskModel: model, ToolName: variant.Function.Name, ToolBytes: len(out)})
				}
				out = truncateRunesWithNote(out, maxToolOutputRunes, variant.Function.Name+" output")
				messages = append(messages, openai.ToolMessage(out, variant.ID))
			case "search_files":
				var args SearchFilesArgs
				if err := json.Unmarshal([]byte(variant.Function.Arguments), &args); err != nil {
					return Result{}, fmt.Errorf("search_files args parse: %w", err)
				}
				path := strings.TrimSpace(args.Path)
				if path == "" {
					path = "."
				}
				sources.add("search_files", args.Query, "under "+path)
				regex := true
				if args.Regex != nil {
					regex = *args.Regex
				}
				out, err := tools.SearchFiles(ctx, workDir, tools.SearchOptions{
					Path:          args.Path,
					Query:         args.Query,
					Regex:         regex,
					CaseSensitive: args.CaseSensitive,
					IncludeHidden: args.IncludeHidden,
					Glob:          args.Glob,
					MaxMatches:    args.MaxMatches,
					MaxBytes:      args.MaxBytes,
				})
				if err != nil {
					if report != nil {
						report(Event{Kind: EventToolResult, TaskModel: model, ToolName: variant.Function.Name, ToolError: err.Error()})
					}
					out = fmt.Sprintf("ERROR: %v", err)
				} else if report != nil {
					report(Event{Kind: EventToolResult, TaskModel: model, ToolName: variant.Function.Name, ToolBytes: len(out)})
				}
				out = truncateRunesWithNote(out, maxToolOutputRunes, variant.Function.Name+" output")
				messages = append(messages, openai.ToolMessage(out, variant.ID))
			default:
				if report != nil {
					report(Event{Kind: EventToolResult, TaskModel: model, ToolName: variant.Function.Name, ToolError: "unknown tool"})
				}
				messages = append(messages, openai.ToolMessage(fmt.Sprintf("ERROR: unknown tool %q", variant.Function.Name), variant.ID))
			}
		}
	}

	// Last-chance: force a final response without tools rather than failing.
	if report != nil {
		report(Event{Kind: EventLLMResponse, TaskModel: model, Message: "Max turns reached; forcing final response."})
	}
	messages = append(messages, openai.SystemMessage("Provide the best possible final response now. Do not call tools."))
	resp, err := client.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{
		Model:    shared.ChatModel(model),
		Messages: messages,
	})
	if err != nil {
		return Result{}, fmt.Errorf("agent completion (final): %w", err)
	}
	if len(resp.Choices) == 0 {
		return Result{}, fmt.Errorf("agent returned no choices (final)")
	}
	text := strings.TrimSpace(resp.Choices[0].Message.Content)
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
