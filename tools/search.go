package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
)

type SearchOptions struct {
	Path          string // relative dir/file to search under (default ".")
	Query         string // required
	Regex         bool   // treat Query as regex (default true)
	CaseSensitive bool   // default false (rg smart-case is off by default)
	IncludeHidden bool   // include dotfiles/dirs
	Glob          string // optional glob filter (rg --glob)
	MaxMatches    int    // max result lines to return
	MaxBytes      int    // max bytes of stdout to return
}

func SearchFiles(ctx context.Context, baseDir string, opt SearchOptions) (string, error) {
	if strings.TrimSpace(opt.Query) == "" {
		return "", fmt.Errorf("query is required")
	}
	if opt.MaxMatches <= 0 {
		opt.MaxMatches = 200
	}
	if opt.MaxMatches > 5000 {
		opt.MaxMatches = 5000
	}
	if opt.MaxBytes <= 0 {
		opt.MaxBytes = 300_000
	}
	if opt.MaxBytes > 2_000_000 {
		opt.MaxBytes = 2_000_000
	}

	rootAbs, err := resolveWithin(baseDir, opt.Path)
	if err != nil {
		return "", err
	}

	if _, err := exec.LookPath("rg"); err == nil {
		out, err := searchWithRG(ctx, rootAbs, opt)
		if err == nil {
			return out, nil
		}
		// If rg exists but failed (e.g. invalid regex), return that error rather than falling back.
		return "", err
	}

	return searchWithFindGrep(ctx, rootAbs, opt)
}

func searchWithRG(ctx context.Context, rootAbs string, opt SearchOptions) (string, error) {
	args := []string{
		"--no-heading",
		"--with-filename",
		"--line-number",
		"--color", "never",
		"--max-count", "1",
		"--max-columns", "400",
	}

	if opt.IncludeHidden {
		args = append(args, "--hidden")
	}
	// Keep searches fast/usable by default.
	args = append(args,
		"--glob", "!.git/**",
		"--glob", "!node_modules/**",
		"--glob", "!vendor/**",
		"--glob", "!dist/**",
		"--glob", "!build/**",
		"--glob", "!.next/**",
		"--glob", "!.turbo/**",
	)

	if strings.TrimSpace(opt.Glob) != "" {
		args = append(args, "--glob", opt.Glob)
	}

	if opt.CaseSensitive {
		args = append(args, "--case-sensitive")
	} else {
		args = append(args, "--ignore-case")
	}

	if !opt.Regex {
		args = append(args, "--fixed-strings")
	}

	// Limit how much rg returns; note --max-count is per-file, so also cap bytes and lines.
	args = append(args, opt.Query, rootAbs)

	cmd := exec.CommandContext(ctx, "rg", args...)
	stdout, stderr, err := runCapped(cmd, opt.MaxBytes)
	if err != nil {
		// rg uses exit code 1 for "no matches"; treat as empty result.
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return "", nil
		}
		msg := strings.TrimSpace(string(stderr))
		if msg != "" {
			return "", fmt.Errorf("rg: %s", msg)
		}
		return "", fmt.Errorf("rg: %w", err)
	}

	return capLines(string(stdout), opt.MaxMatches), nil
}

func searchWithFindGrep(ctx context.Context, rootAbs string, opt SearchOptions) (string, error) {
	findArgs := []string{rootAbs, "-type", "f"}
	if !opt.IncludeHidden {
		// Skip dotfiles and dot-directories.
		findArgs = append(findArgs, "-not", "-path", "*/.*/*", "-not", "-name", ".*")
	}
	// Skip common large dirs.
	for name := range defaultIgnoreNames {
		findArgs = append(findArgs, "-not", "-path", "*/"+name+"/*")
	}
	findArgs = append(findArgs, "-print0")

	grepArgs := []string{"-nH"}
	if !opt.CaseSensitive {
		grepArgs = append(grepArgs, "-i")
	}
	if !opt.Regex {
		grepArgs = append(grepArgs, "-F")
	}
	grepArgs = append(grepArgs, "--", opt.Query)

	// Pipeline: find ... -print0 | xargs -0 grep ...
	findCmd := exec.CommandContext(ctx, "find", findArgs...)
	grepCmd := exec.CommandContext(ctx, "xargs", append([]string{"-0", "grep"}, grepArgs...)...)

	r, w := io.Pipe()
	findCmd.Stdout = w
	findCmd.Stderr = &bytes.Buffer{}
	grepCmd.Stdin = r

	var outBuf bytes.Buffer
	grepCmd.Stdout = &outBuf
	var errBuf bytes.Buffer
	grepCmd.Stderr = &errBuf

	if err := grepCmd.Start(); err != nil {
		_ = w.Close()
		_ = r.Close()
		return "", fmt.Errorf("xargs/grep start: %w", err)
	}
	if err := findCmd.Start(); err != nil {
		_ = w.Close()
		_ = r.Close()
		_ = grepCmd.Wait()
		return "", fmt.Errorf("find start: %w", err)
	}

	findErr := findCmd.Wait()
	_ = w.CloseWithError(findErr)
	_ = r.Close()
	grepErr := grepCmd.Wait()

	// grep exit code 1 means "no matches" (not an error).
	if grepErr != nil {
		var ee *exec.ExitError
		if errors.As(grepErr, &ee) && ee.ExitCode() == 1 {
			return "", nil
		}
		msg := strings.TrimSpace(errBuf.String())
		if msg != "" {
			return "", fmt.Errorf("grep: %s", msg)
		}
		return "", fmt.Errorf("grep: %w", grepErr)
	}
	if findErr != nil {
		return "", fmt.Errorf("find: %w", findErr)
	}

	s := outBuf.String()
	if len(s) > opt.MaxBytes {
		s = s[:opt.MaxBytes] + fmt.Sprintf("\n\n[TRUNCATED: showed first %d bytes]", opt.MaxBytes)
	}
	return capLines(s, opt.MaxMatches), nil
}

func capLines(s string, maxLines int) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	if len(lines) == 0 {
		return ""
	}
	// Drop possible trailing empty line for cleaner counting.
	if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) <= maxLines {
		return strings.Join(lines, "\n")
	}
	lines = lines[:maxLines]
	return strings.Join(lines, "\n") + "\n\n[TRUNCATED: showed first " + strconv.Itoa(maxLines) + " matches]"
}

func runCapped(cmd *exec.Cmd, maxBytes int) ([]byte, []byte, error) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	out := stdout.Bytes()
	if len(out) > maxBytes {
		out = out[:maxBytes]
		out = append(out, []byte(fmt.Sprintf("\n\n[TRUNCATED: showed first %d bytes]", maxBytes))...)
	}
	return out, stderr.Bytes(), err
}
