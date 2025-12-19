package agent

type EventKind string

const (
	EventLLMRequest  EventKind = "llm_request"
	EventLLMResponse EventKind = "llm_response"
	EventToolCall    EventKind = "tool_call"
	EventToolResult  EventKind = "tool_result"
)

type Event struct {
	Kind      EventKind
	TaskID    string
	TaskModel string

	ToolName      string
	ToolArguments string
	ToolError     string
	ToolBytes     int

	Message string
}
