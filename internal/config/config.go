package config

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/viper"
)

type Config struct {
	// Orchestrator is deprecated; prefer selecting an agent with role "orchestrator".
	Orchestrator OrchestratorConfig `mapstructure:"orchestrator"`
	Agents       []AgentConfig      `mapstructure:"agents"`
	JinaToken    string             `mapstructure:"jina_token"`
	ReportsDir   string             `mapstructure:"reports_dir"`
}

type OrchestratorConfig struct {
	Provider string `mapstructure:"provider"`
	Model    string `mapstructure:"model"`
	BaseURL  string `mapstructure:"base_url"`
}

type AgentConfig struct {
	Provider string `mapstructure:"provider"`
	Model    string `mapstructure:"model"`
	BaseURL  string `mapstructure:"base_url"`
	// Tier is a human-friendly "power" label used for routing decisions.
	// Supported values: small, medium, large.
	Tier string `mapstructure:"tier"`
	// Roles describe what this agent is best suited for, e.g. "search", "scrape", "summary", "title".
	Roles []string `mapstructure:"roles"`
	// Capability is a deprecated numeric strength score (higher = smarter/more capable).
	// Intended range: 1..10. If set and Tier is empty, Tier will be inferred.
	Capability int `mapstructure:"capability"`
}

func Load() (Config, error) {
	v := viper.New()

	v.SetConfigName("scout")
	v.SetConfigType("yaml")
	v.AddConfigPath(".")
	v.AddConfigPath("$HOME/.config/scout")
	v.AddConfigPath("$HOME")

	v.SetEnvPrefix("SCOUT")
	v.AutomaticEnv()
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))

	v.SetDefault("agents", []map[string]any{
		{"provider": "openai", "model": "gpt-4.1-mini", "base_url": "", "tier": "medium", "roles": []string{"orchestrator", "planning", "general"}},
	})
	v.SetDefault("jina_token", "")
	v.SetDefault("reports_dir", "reports")

	_ = v.ReadInConfig()

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return Config{}, fmt.Errorf("config unmarshal: %w", err)
	}
	for i := range cfg.Agents {
		cfg.Agents[i].Provider = normalizeProvider(cfg.Agents[i].Provider)
	}

	if len(cfg.Agents) == 0 {
		return Config{}, fmt.Errorf("agents must contain at least one entry")
	}
	for i, a := range cfg.Agents {
		if strings.TrimSpace(a.Provider) == "" {
			return Config{}, fmt.Errorf("agents[%d].provider is required", i)
		}
		if err := validateProvider(a.Provider); err != nil {
			return Config{}, fmt.Errorf("agents[%d].provider: %w", i, err)
		}
		if strings.TrimSpace(a.Model) == "" {
			return Config{}, fmt.Errorf("agents[%d].model is required", i)
		}
		if a.Provider == "ollama" && strings.TrimSpace(a.BaseURL) == "" {
			cfg.Agents[i].BaseURL = "http://localhost:11434/v1"
		}

		cfg.Agents[i].Tier = normalizeTier(cfg.Agents[i].Tier)
		if cfg.Agents[i].Tier == "" {
			cfg.Agents[i].Tier = inferTierFromCapability(cfg.Agents[i].Capability)
		}
		if err := validateTier(cfg.Agents[i].Tier); err != nil {
			return Config{}, fmt.Errorf("agents[%d].tier: %w", i, err)
		}

		cfg.Agents[i].Roles = normalizeRoles(cfg.Agents[i].Roles)
		if len(cfg.Agents[i].Roles) == 0 {
			cfg.Agents[i].Roles = []string{"general"}
		}
		if err := validateRoles(cfg.Agents[i].Roles); err != nil {
			return Config{}, fmt.Errorf("agents[%d].roles: %w", i, err)
		}
	}

	// Back-compat: if an explicit orchestrator config exists, convert it into an agent.
	cfg.Orchestrator.Provider = normalizeProvider(cfg.Orchestrator.Provider)
	cfg.Orchestrator.Model = strings.TrimSpace(cfg.Orchestrator.Model)
	cfg.Orchestrator.BaseURL = strings.TrimSpace(cfg.Orchestrator.BaseURL)
	if cfg.Orchestrator.Provider != "" || cfg.Orchestrator.Model != "" || cfg.Orchestrator.BaseURL != "" {
		if cfg.Orchestrator.Provider == "" || cfg.Orchestrator.Model == "" {
			return Config{}, fmt.Errorf("orchestrator.provider and orchestrator.model must both be set (or omit orchestrator entirely)")
		}
		if err := validateProvider(cfg.Orchestrator.Provider); err != nil {
			return Config{}, fmt.Errorf("orchestrator.provider: %w", err)
		}
		if cfg.Orchestrator.Provider == "ollama" && cfg.Orchestrator.BaseURL == "" {
			cfg.Orchestrator.BaseURL = "http://localhost:11434/v1"
		}

		cfg.Agents = append(cfg.Agents, AgentConfig{
			Provider: cfg.Orchestrator.Provider,
			Model:    cfg.Orchestrator.Model,
			BaseURL:  cfg.Orchestrator.BaseURL,
			Tier:     "large",
			Roles:    []string{"orchestrator", "planning"},
		})
		// Clear deprecated field to avoid ambiguity downstream.
		cfg.Orchestrator = OrchestratorConfig{}
	}

	if _, err := cfg.ResolveOrchestrator(); err != nil {
		return Config{}, err
	}

	if strings.HasPrefix(cfg.JinaToken, "$") {
		envKey := strings.TrimPrefix(cfg.JinaToken, "$")
		if strings.TrimSpace(envKey) == "" {
			return Config{}, fmt.Errorf("jina_token references empty env var")
		}
		val := strings.TrimSpace(os.Getenv(envKey))
		if val == "" {
			return Config{}, fmt.Errorf("jina_token references env var %q but it is not set", envKey)
		}
		cfg.JinaToken = val
	}

	cfg.ReportsDir = strings.TrimSpace(cfg.ReportsDir)
	if cfg.ReportsDir == "" {
		cfg.ReportsDir = "reports"
	}
	return cfg, nil
}

func (c Config) ResolveOrchestrator() (AgentConfig, error) {
	best := AgentConfig{}
	bestScore := -1
	for _, a := range c.Agents {
		if !hasRole(a.Roles, "orchestrator") {
			continue
		}
		score := tierScore(a.Tier)
		if score > bestScore {
			best = a
			bestScore = score
		}
	}
	if bestScore < 0 {
		return AgentConfig{}, fmt.Errorf("no agent has role \"orchestrator\" (add `roles: [orchestrator, ...]` to one agent)")
	}
	return best, nil
}

// ResolveByRole selects an agent with the given role.
// It prefers the lowest tier that matches (small < medium < large) to keep routine tasks cheap.
// If no agent has the role, it falls back to the orchestrator.
func (c Config) ResolveByRole(role string) (AgentConfig, error) {
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "" {
		return AgentConfig{}, fmt.Errorf("role is required")
	}

	best := AgentConfig{}
	bestScore := 999
	for _, a := range c.Agents {
		if !hasRole(a.Roles, role) {
			continue
		}
		score := tierScore(a.Tier)
		if score == 0 {
			continue
		}
		if score < bestScore {
			best = a
			bestScore = score
		}
	}
	if bestScore != 999 {
		return best, nil
	}
	return c.ResolveOrchestrator()
}

func hasRole(roles []string, role string) bool {
	role = strings.ToLower(strings.TrimSpace(role))
	for _, r := range roles {
		if r == role {
			return true
		}
	}
	return false
}

func tierScore(tier string) int {
	switch normalizeTier(tier) {
	case "small":
		return 1
	case "medium":
		return 2
	case "large":
		return 3
	default:
		return 0
	}
}

func normalizeProvider(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func validateProvider(p string) error {
	switch p {
	case "openai", "ollama":
		return nil
	default:
		return fmt.Errorf("unsupported provider %q (supported: openai, ollama)", p)
	}
}

func normalizeTier(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func validateTier(tier string) error {
	switch tier {
	case "small", "medium", "large":
		return nil
	default:
		return fmt.Errorf("unsupported tier %q (supported: small, medium, large)", tier)
	}
}

func inferTierFromCapability(cap int) string {
	// Back-compat mapping for older configs.
	switch {
	case cap >= 8:
		return "large"
	case cap >= 4:
		return "medium"
	case cap >= 1:
		return "small"
	default:
		return "medium"
	}
}

func normalizeRoles(roles []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(roles))
	for _, r := range roles {
		r = strings.ToLower(strings.TrimSpace(r))
		// Back-compat: "synthesis" was renamed to "summary".
		if r == "synthesis" {
			r = "summary"
		}
		if r == "" {
			continue
		}
		if _, ok := seen[r]; ok {
			continue
		}
		seen[r] = struct{}{}
		out = append(out, r)
	}
	return out
}

func validateRoles(roles []string) error {
	for _, r := range roles {
		switch r {
		case "general", "planning", "search", "scrape", "summary", "title", "code", "files", "orchestrator":
			// ok
		default:
			return fmt.Errorf("unsupported role %q (supported: general, orchestrator, planning, search, scrape, summary, title, code, files)", r)
		}
	}
	return nil
}
