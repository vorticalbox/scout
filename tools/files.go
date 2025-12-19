package tools

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var defaultIgnoreNames = map[string]struct{}{
	".git":         {},
	".hg":          {},
	".svn":         {},
	"node_modules": {},
	"vendor":       {},
	"dist":         {},
	"build":        {},
	".next":        {},
	".turbo":       {},
}

var taskIDPrefix = regexp.MustCompile(`^t\d+_`)

func resolveWithin(baseDir string, relPath string) (string, error) {
	baseDir = strings.TrimSpace(baseDir)
	if baseDir == "" {
		return "", fmt.Errorf("baseDir is required")
	}

	relPath = strings.TrimSpace(relPath)
	if relPath == "" {
		relPath = "."
	}

	if filepath.IsAbs(relPath) {
		return "", fmt.Errorf("path must be relative to the current directory")
	}

	cleanRel := filepath.Clean(relPath)
	if cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path escapes the current directory")
	}

	baseAbs, err := filepath.Abs(baseDir)
	if err != nil {
		return "", fmt.Errorf("abs baseDir: %w", err)
	}
	targetAbs, err := filepath.Abs(filepath.Join(baseAbs, cleanRel))
	if err != nil {
		return "", fmt.Errorf("abs path: %w", err)
	}

	rel, err := filepath.Rel(baseAbs, targetAbs)
	if err != nil {
		return "", fmt.Errorf("rel path: %w", err)
	}
	rel = filepath.Clean(rel)
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path escapes the current directory")
	}

	return targetAbs, nil
}

func ListFiles(baseDir string, relPath string, recursive bool, includeHidden bool, maxEntries int) (string, error) {
	if maxEntries <= 0 {
		maxEntries = 2000
	}
	if maxEntries > 20_000 {
		maxEntries = 20_000
	}

	rootAbs, err := resolveWithin(baseDir, relPath)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(rootAbs)
	if err != nil {
		hint := ""
		if os.IsNotExist(err) && taskIDPrefix.MatchString(strings.TrimSpace(relPath)) {
			hint = " (hint: this looks like a task id; task outputs are provided inline and are not files)"
		}
		return "", fmt.Errorf("stat: %w%s", err, hint)
	}
	if !st.IsDir() {
		return "", fmt.Errorf("path is not a directory")
	}

	baseAbs, err := filepath.Abs(strings.TrimSpace(baseDir))
	if err != nil {
		return "", fmt.Errorf("abs baseDir: %w", err)
	}

	entries := make([]string, 0, 256)

	ignore := func(name string) bool {
		if !includeHidden && strings.HasPrefix(name, ".") {
			return true
		}
		if _, ok := defaultIgnoreNames[name]; ok {
			return true
		}
		return false
	}

	if !recursive {
		dirEntries, err := os.ReadDir(rootAbs)
		if err != nil {
			return "", fmt.Errorf("readdir: %w", err)
		}
		for _, de := range dirEntries {
			name := de.Name()
			if ignore(name) {
				continue
			}
			abs := filepath.Join(rootAbs, name)
			rel, err := filepath.Rel(baseAbs, abs)
			if err != nil {
				continue
			}
			if de.IsDir() {
				rel += string(filepath.Separator)
			}
			entries = append(entries, filepath.ToSlash(rel))
			if len(entries) >= maxEntries {
				break
			}
		}
		sort.Strings(entries)
		return strings.Join(entries, "\n"), nil
	}

	walkErr := filepath.WalkDir(rootAbs, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == rootAbs {
			return nil
		}

		name := d.Name()
		if ignore(name) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		rel, err := filepath.Rel(baseAbs, path)
		if err != nil {
			return nil
		}
		if d.IsDir() {
			rel += string(filepath.Separator)
		}
		entries = append(entries, filepath.ToSlash(rel))
		if len(entries) >= maxEntries {
			return io.EOF
		}
		return nil
	})

	if walkErr != nil && walkErr != io.EOF {
		return "", fmt.Errorf("walk: %w", walkErr)
	}

	sort.Strings(entries)
	if len(entries) == 0 {
		return "", nil
	}
	return strings.Join(entries, "\n"), nil
}

func ReadFile(baseDir string, relPath string, maxBytes int) (string, error) {
	if strings.TrimSpace(relPath) == "" {
		return "", fmt.Errorf("path is required")
	}

	if maxBytes <= 0 {
		maxBytes = 200_000
	}
	if maxBytes > 2_000_000 {
		maxBytes = 2_000_000
	}

	abs, err := resolveWithin(baseDir, relPath)
	if err != nil {
		return "", err
	}

	st, err := os.Stat(abs)
	if err != nil {
		hint := ""
		if os.IsNotExist(err) && taskIDPrefix.MatchString(strings.TrimSpace(relPath)) {
			hint = " (hint: this looks like a task id; task outputs are provided inline and are not files)"
		}
		return "", fmt.Errorf("stat: %w%s", err, hint)
	}
	if st.IsDir() {
		return "", fmt.Errorf("path is a directory")
	}

	f, err := os.Open(abs)
	if err != nil {
		return "", fmt.Errorf("open: %w", err)
	}
	defer f.Close()

	var buf bytes.Buffer
	_, err = io.CopyN(&buf, f, int64(maxBytes)+1)
	if err != nil && err != io.EOF {
		return "", fmt.Errorf("read: %w", err)
	}

	b := buf.Bytes()
	truncated := false
	if len(b) > maxBytes {
		b = b[:maxBytes]
		truncated = true
	}

	out := string(b)
	if truncated {
		out += fmt.Sprintf("\n\n[TRUNCATED: showed first %d bytes]", maxBytes)
	}
	return out, nil
}
