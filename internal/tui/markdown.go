package tui

import (
	"sync"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/glamour/ansi"
	glamourstyles "github.com/charmbracelet/glamour/styles"
)

type mdRenderer struct {
	mu     sync.Mutex
	byWrap map[int]*glamour.TermRenderer
}

func newMDRenderer() *mdRenderer {
	return &mdRenderer{byWrap: map[int]*glamour.TermRenderer{}}
}

func (r *mdRenderer) Render(md string, wrap int) string {
	if wrap <= 0 {
		wrap = 80
	}
	if wrap > 200 {
		wrap = 200
	}

	r.mu.Lock()
	tr, ok := r.byWrap[wrap]
	if !ok {
		var err error
		style := markdownStyle()
		tr, err = glamour.NewTermRenderer(
			// Avoid glamour's auto-style background detection, which can emit OSC queries
			// and leak terminal responses into Bubble Tea input.
			glamour.WithStyles(style),
			glamour.WithWordWrap(wrap),
			// Wrap GFM tables to fit narrow panes (prevents right-edge truncation).
			glamour.WithTableWrap(true),
			glamour.WithPreservedNewLines(),
		)
		if err != nil {
			r.mu.Unlock()
			return md
		}
		r.byWrap[wrap] = tr
	}
	r.mu.Unlock()

	out, err := tr.Render(md)
	if err != nil {
		return md
	}
	return out
}

func markdownStyle() ansi.StyleConfig {
	// Base on the default dark style, but render headings without Markdown "##" prefixes.
	cfg := glamourstyles.DarkStyleConfig
	underline := true
	bold := true

	cfg.H2.StylePrimitive.Prefix = ""
	cfg.H2.StylePrimitive.Underline = &underline
	cfg.H2.StylePrimitive.Bold = &bold

	cfg.H3.StylePrimitive.Prefix = ""
	cfg.H3.StylePrimitive.Bold = &bold

	cfg.H4.StylePrimitive.Prefix = ""
	cfg.H4.StylePrimitive.Bold = &bold

	cfg.H5.StylePrimitive.Prefix = ""
	cfg.H5.StylePrimitive.Bold = &bold

	cfg.H6.StylePrimitive.Prefix = ""
	cfg.H6.StylePrimitive.Bold = &bold

	return cfg
}
