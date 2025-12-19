package llm

import (
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
)

type Pool struct {
	openAIKey string

	mu      sync.Mutex
	clients map[string]*openai.Client
}

func NewPoolFromEnv() *Pool {
	return &Pool{
		openAIKey: strings.TrimSpace(os.Getenv("OPENAI_API_KEY")),
		clients:   map[string]*openai.Client{},
	}
}

func (p *Pool) Get(provider string, baseURL string) (*openai.Client, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	baseURL = strings.TrimSpace(baseURL)

	key := provider + "|" + baseURL

	p.mu.Lock()
	defer p.mu.Unlock()

	if c, ok := p.clients[key]; ok {
		return c, nil
	}

	c, err := p.newClient(provider, baseURL)
	if err != nil {
		return nil, err
	}
	p.clients[key] = c
	return c, nil
}

func (p *Pool) newClient(provider string, baseURL string) (*openai.Client, error) {
	var c openai.Client
	switch provider {
	case "openai":
		if p.openAIKey == "" {
			return nil, fmt.Errorf("OPENAI_API_KEY is not set (required for provider=openai)")
		}
		c = openai.NewClient(option.WithAPIKey(p.openAIKey))
	case "ollama":
		if baseURL == "" {
			baseURL = "http://localhost:11434/v1"
		}
		// Ollama can expose an OpenAI-compatible API under /v1. It doesn't require an API key
		// but many SDKs expect one, so we provide a harmless placeholder.
		c = openai.NewClient(
			option.WithBaseURL(baseURL),
			option.WithAPIKey("ollama"),
		)
	default:
		return nil, fmt.Errorf("unknown provider %q", provider)
	}
	return &c, nil
}
