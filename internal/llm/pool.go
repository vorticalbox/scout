package llm

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/openai"
	"charm.land/fantasy/providers/openaicompat"
)

type Pool struct {
	openAIKey string

	mu        sync.Mutex
	providers map[string]fantasy.Provider
}

func NewPoolFromEnv() *Pool {
	return &Pool{
		openAIKey: strings.TrimSpace(os.Getenv("OPENAI_API_KEY")),
		providers: map[string]fantasy.Provider{},
	}
}

func (p *Pool) GetModel(ctx context.Context, provider string, baseURL string, model string) (fantasy.LanguageModel, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	baseURL = strings.TrimSpace(baseURL)
	model = strings.TrimSpace(model)
	if model == "" {
		return nil, fmt.Errorf("model is required")
	}

	key := provider + "|" + baseURL

	p.mu.Lock()
	prov, ok := p.providers[key]
	if !ok {
		var err error
		prov, err = p.newProvider(provider, baseURL)
		if err != nil {
			p.mu.Unlock()
			return nil, err
		}
		p.providers[key] = prov
	}
	p.mu.Unlock()
	return prov.LanguageModel(ctx, model)
}

func (p *Pool) newProvider(provider string, baseURL string) (fantasy.Provider, error) {
	switch provider {
	case "openai":
		if p.openAIKey == "" {
			return nil, fmt.Errorf("OPENAI_API_KEY is not set (required for provider=openai)")
		}
		opts := []openai.Option{openai.WithAPIKey(p.openAIKey)}
		if baseURL != "" {
			opts = append(opts, openai.WithBaseURL(baseURL))
		}
		return openai.New(opts...)
	case "ollama":
		if baseURL == "" {
			baseURL = "http://localhost:11434/v1"
		}
		return openaicompat.New(
			openaicompat.WithBaseURL(baseURL),
			openaicompat.WithAPIKey("ollama"),
		)
	default:
		return nil, fmt.Errorf("unknown provider %q", provider)
	}
}
