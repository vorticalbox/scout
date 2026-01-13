package orchestrator

import (
	"context"
	"strings"

	"charm.land/fantasy"
)

func callTextModel(ctx context.Context, model fantasy.LanguageModel, system string, user string) (string, error) {
	resp, err := model.Generate(ctx, fantasy.Call{
		Prompt: fantasy.Prompt{
			fantasy.NewSystemMessage(system),
			fantasy.NewUserMessage(user),
		},
	})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(responseText(resp.Content)), nil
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
