package orchestrator

import (
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/shared"
)

func taskJSONSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":      map[string]any{"type": "string"},
			"summary": map[string]any{"type": "string"},
			"prompt":  map[string]any{"type": "string"},
			"depends_on": map[string]any{
				"type":  "array",
				"items": map[string]any{"type": "string"},
			},
			"agent": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"provider": map[string]any{"type": "string", "enum": []string{"openai", "ollama"}},
					"model":    map[string]any{"type": "string"},
					"base_url": map[string]any{"type": "string"},
				},
				"required":             []string{"provider", "model"},
				"additionalProperties": false,
			},
		},
		"required":             []string{"id", "summary", "prompt", "agent"},
		"additionalProperties": false,
	}
}

func planResponseFormat() openai.ChatCompletionNewParamsResponseFormatUnion {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"title": map[string]any{"type": "string"},
			"tasks": map[string]any{"type": "array", "items": taskJSONSchema(), "minItems": 1},
		},
		"required":             []string{"title", "tasks"},
		"additionalProperties": false,
	}

	rf := shared.ResponseFormatJSONSchemaParam{
		JSONSchema: shared.ResponseFormatJSONSchemaJSONSchemaParam{
			Name:        "plan",
			Description: param.NewOpt("Task plan for a coding agent orchestrator."),
			Strict:      param.NewOpt(true),
			Schema:      schema,
		},
	}

	return openai.ChatCompletionNewParamsResponseFormatUnion{OfJSONSchema: &rf}
}

func expandResponseFormat() openai.ChatCompletionNewParamsResponseFormatUnion {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"tasks": map[string]any{"type": "array", "items": taskJSONSchema()},
		},
		"required":             []string{"tasks"},
		"additionalProperties": false,
	}

	rf := shared.ResponseFormatJSONSchemaParam{
		JSONSchema: shared.ResponseFormatJSONSchemaJSONSchemaParam{
			Name:        "expand",
			Description: param.NewOpt("Additional tasks to append to an existing plan."),
			Strict:      param.NewOpt(true),
			Schema:      schema,
		},
	}

	return openai.ChatCompletionNewParamsResponseFormatUnion{OfJSONSchema: &rf}
}
