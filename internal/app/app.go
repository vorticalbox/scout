package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	tea "github.com/charmbracelet/bubbletea"

	"scout/internal/config"
	"scout/internal/llm"
	"scout/internal/tui"
)

func Run(_ []string) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	pool := llm.NewPoolFromEnv()

	p := tea.NewProgram(
		tui.NewModel(cfg, pool, ctx),
		tea.WithAltScreen(),
	)
	if _, err := p.Run(); err != nil {
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return fmt.Errorf("tui run: %w", err)
	}
	return nil
}
