package tools

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// WebScrape fetches a URL via Jina reader and returns cleaned content for LLMs
func WebScrape(ctx context.Context, rawURL string) (string, error) {
	return WebScrapeWithToken(ctx, rawURL, os.Getenv("JINA_TOKEN"))
}

// WebScrapeWithToken fetches a URL via Jina reader using the provided Jina token.
func WebScrapeWithToken(ctx context.Context, rawURL string, token string) (string, error) {
	if strings.TrimSpace(rawURL) == "" {
		return "", fmt.Errorf("url parameter is required")
	}

	if token == "" {
		return "", fmt.Errorf("jina token is not set")
	}

	jinaURL := "https://r.jina.ai/" + rawURL
	slog.Debug("web_scrape contacting jina", "url", jinaURL)

	client := &http.Client{Timeout: 60 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jinaURL, nil)
	if err != nil {
		return "", fmt.Errorf("request build error: %w", err)
	}

	// Set headers for optimal response
	req.Header.Set("X-No-Cache", "true")
	req.Header.Set("X-With-Images-Summary", "true")
	req.Header.Set("X-With-Links-Summary", "true")
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", token))

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("error scraping web page: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("read error: %w", err)
	}

	content := string(body)

	// Trim content at the last occurrence of "Images:" to reduce tokens
	if idx := strings.LastIndex(content, "Images:"); idx != -1 {
		content = strings.TrimSpace(content[:idx])
	}

	slog.Debug("web_scrape response", "bytes", len(content))
	return content, nil
}

// WebSearch performs a query using Jina Search API and returns the textual response
func WebSearch(ctx context.Context, query string) (string, error) {
	return WebSearchWithToken(ctx, query, os.Getenv("JINA_TOKEN"))
}

// WebSearchWithToken performs a query using Jina Search API using the provided Jina token.
func WebSearchWithToken(ctx context.Context, query string, token string) (string, error) {
	if strings.TrimSpace(query) == "" {
		return "", fmt.Errorf("query parameter is required")
	}

	if token == "" {
		return "", fmt.Errorf("jina token is not set")
	}

	escaped := url.QueryEscape(query)
	searchURL := fmt.Sprintf("https://s.jina.ai/?q=%s", escaped)
	slog.Debug("web_search contacting jina", "url", searchURL)

	client := &http.Client{Timeout: 30 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, searchURL, nil)
	if err != nil {
		return "", fmt.Errorf("request build error: %w", err)
	}

	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", token))
	req.Header.Set("X-Respond-With", "no-content")

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("error searching web: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("read error: %w", err)
	}

	slog.Debug("web_search response", "bytes", len(body))
	return string(body), nil
}
