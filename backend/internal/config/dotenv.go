package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var envKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// LoadDotEnv loads KEY=VALUE pairs from a .env file into the process environment
// without overwriting variables that are already set in the environment.
// If the file does not exist, it returns ("", nil).
func LoadDotEnv(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		path = ".env"
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()

	entries, err := parseDotEnv(f, path)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if _, exists := os.LookupEnv(entry.key); exists {
			continue
		}
		if err := os.Setenv(entry.key, entry.value); err != nil {
			return "", fmt.Errorf("set env %s from %s: %w", entry.key, path, err)
		}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path, nil
	}
	return abs, nil
}

// DotEnvPathForConfig resolves the .env file alongside configPath, or ".env" in
// the current working directory when configPath is empty.
func DotEnvPathForConfig(configPath string) string {
	if strings.TrimSpace(configPath) == "" {
		return ".env"
	}
	return filepath.Join(filepath.Dir(configPath), ".env")
}

// EnvVar represents a single environment variable for diagnostic logging.
type EnvVar struct {
	Key   string
	Value string
}

// ActivePreviewEnv returns all currently set PREVIEW_* environment variables
// sorted by key, with sensitive values (keys, secrets, tokens, passwords) masked.
func ActivePreviewEnv() []EnvVar {
	var vars []EnvVar
	for _, entry := range os.Environ() {
		key, val, ok := strings.Cut(entry, "=")
		if !ok || !strings.HasPrefix(key, "PREVIEW_") {
			continue
		}
		if isSensitiveEnvKey(key) {
			if val == "" {
				val = "(empty)"
			} else {
				val = "***"
			}
		}
		vars = append(vars, EnvVar{Key: key, Value: val})
	}
	sort.Slice(vars, func(i, j int) bool { return vars[i].Key < vars[j].Key })
	return vars
}

func isSensitiveEnvKey(key string) bool {
	upper := strings.ToUpper(key)
	for _, word := range []string{"KEY", "SECRET", "TOKEN", "PASSWORD", "PASS"} {
		if strings.Contains(upper, word) {
			return true
		}
	}
	return false
}

type dotEnvEntry struct {
	key   string
	value string
}

func parseDotEnv(f *os.File, path string) ([]dotEnvEntry, error) {
	var entries []dotEnvEntry
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 16<<10), 256<<10)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := scanner.Text()
		if lineNo == 1 {
			line = strings.TrimPrefix(line, "\ufeff")
		}
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
			line = strings.TrimSpace(line[len("export"):])
		}
		key, rawVal, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%s:%d: expected KEY=VALUE", path, lineNo)
		}
		key = strings.TrimSpace(key)
		if !envKeyPattern.MatchString(key) {
			return nil, fmt.Errorf("%s:%d: invalid variable name %q", path, lineNo, key)
		}
		val, err := parseDotEnvValue(strings.TrimSpace(rawVal))
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, lineNo, err)
		}
		entries = append(entries, dotEnvEntry{key: key, value: val})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return entries, nil
}

func parseDotEnvValue(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	switch raw[0] {
	case '\'':
		end := strings.IndexByte(raw[1:], '\'')
		if end < 0 {
			return "", errors.New("unterminated single-quoted value")
		}
		rest := strings.TrimSpace(raw[end+2:])
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return "", errors.New("unexpected trailing characters after single-quoted value")
		}
		return raw[1 : end+1], nil
	case '"':
		var b strings.Builder
		escaped := false
		for i := 1; i < len(raw); i++ {
			ch := raw[i]
			if escaped {
				switch ch {
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				case '"', '\\':
					b.WriteByte(ch)
				default:
					b.WriteByte('\\')
					b.WriteByte(ch)
				}
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				rest := strings.TrimSpace(raw[i+1:])
				if rest != "" && !strings.HasPrefix(rest, "#") {
					return "", errors.New("unexpected trailing characters after double-quoted value")
				}
				return b.String(), nil
			}
			b.WriteByte(ch)
		}
		return "", errors.New("unterminated double-quoted value")
	default:
		// Strip inline comments preceded by whitespace (e.g. "5 # MiB").
		for i := 0; i < len(raw); i++ {
			if raw[i] == '#' && i > 0 && (raw[i-1] == ' ' || raw[i-1] == '\t') {
				return strings.TrimSpace(raw[:i]), nil
			}
		}
		return raw, nil
	}
}
