package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const defaultConfigPath = "/etc/restic/restic.env"

// Config holds all KEY=VALUE pairs from the env file.
type Config map[string]string

// loadConfig reads a simple env file: KEY=VALUE per line, optional export
// prefix, # comments, and optional single or double quotes around the value.
func loadConfig(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	cfg := Config{}
	scanner := bufio.NewScanner(f)
	for n := 1; scanner.Scan(); n++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		rawKey, rawValue, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%s:%d: expected KEY=VALUE", path, n)
		}
		key := strings.TrimLeft(rawKey, " \t")
		if strings.HasPrefix(key, "export ") || strings.HasPrefix(key, "export\t") {
			key = key[len("export"):]
		}
		key = strings.TrimSpace(key)
		if key == "" {
			return nil, fmt.Errorf("%s:%d: empty key", path, n)
		}

		value, err := parseConfigValue(rawValue)
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, n, err)
		}
		cfg[key] = value
	}
	return cfg, scanner.Err()
}

func parseConfigValue(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if len(value) > 0 && value[0] == '\'' {
		end := strings.IndexByte(value[1:], '\'')
		if end < 0 {
			return "", fmt.Errorf("unterminated quote")
		}
		rest := strings.TrimSpace(value[1+end+1:])
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return "", fmt.Errorf("invalid trailing characters after closing quote")
		}
		return value[1 : 1+end], nil
	}
	if len(value) > 0 && value[0] == '"' {
		var b strings.Builder
		for i := 1; i < len(value); {
			switch value[i] {
			case '\\':
				if i+1 >= len(value) {
					return "", fmt.Errorf("unterminated quote")
				}
				if value[i+1] == '"' || value[i+1] == '\\' {
					b.WriteByte(value[i+1])
				} else {
					b.WriteByte('\\')
					b.WriteByte(value[i+1])
				}
				i += 2
			case '"':
				rest := strings.TrimSpace(value[i+1:])
				if rest != "" && !strings.HasPrefix(rest, "#") {
					return "", fmt.Errorf("invalid trailing characters after closing quote")
				}
				return b.String(), nil
			default:
				b.WriteByte(value[i])
				i++
			}
		}
		return "", fmt.Errorf("unterminated quote")
	}

	if strings.HasPrefix(value, "#") {
		return "", nil
	}
	for i := 1; i < len(value); i++ {
		if value[i] == '#' && (value[i-1] == ' ' || value[i-1] == '\t') {
			return strings.TrimSpace(value[:i]), nil
		}
	}
	return value, nil
}

// get returns the value for key, or def if it is unset or empty.
func (c Config) get(key, def string) string {
	if v := c[key]; v != "" {
		return v
	}
	return def
}

// effectiveEnv returns the value from c if key is defined there, otherwise
// falling back to the process environment.
func (c Config) effectiveEnv(key string) string {
	if v, ok := c[key]; ok {
		return v
	}
	return os.Getenv(key)
}

// hasPassword reports whether any restic repository password mechanism is configured.
func (c Config) hasPassword() bool {
	return c.effectiveEnv("RESTIC_PASSWORD") != "" ||
		c.effectiveEnv("RESTIC_PASSWORD_FILE") != "" ||
		c.effectiveEnv("RESTIC_PASSWORD_COMMAND") != ""
}

// environ returns the current environment overridden by config values, so that
// restic sees RESTIC_REPOSITORY, RESTIC_CACHE_DIR, etc.
func (c Config) environ() []string {
	var env []string
	for _, entry := range os.Environ() {
		k, _, _ := strings.Cut(entry, "=")
		if _, overridden := c[k]; !overridden {
			env = append(env, entry)
		}
	}
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		env = append(env, k+"="+c[k])
	}
	return env
}

// BackupDir is one entry of BACKUP_DIRS.
type BackupDir struct {
	Path string
	Tag  string
}

// splitFields splits s on unquoted ASCII whitespace (space/tab), supporting
// single quotes (literal), double quotes (\" and \\ escapes), and unquoted \ escapes.
// Empty quoted tokens (e.g. "") are preserved as "" so callers can reject them.
func splitFields(s string) ([]string, error) {
	var fields []string
	var cur strings.Builder
	inToken := false
	i := 0
	for i < len(s) {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			if inToken {
				fields = append(fields, cur.String())
				cur.Reset()
				inToken = false
			}
			i++
			continue
		}
		inToken = true
		switch c {
		case '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return nil, fmt.Errorf("unterminated quote")
			}
			cur.WriteString(s[i+1 : i+1+end])
			i += end + 2
		case '"':
			i++
			closed := false
			for i < len(s) {
				if s[i] == '\\' {
					if i+1 >= len(s) {
						return nil, fmt.Errorf("unterminated quote")
					}
					if s[i+1] == '"' || s[i+1] == '\\' {
						cur.WriteByte(s[i+1])
					} else {
						cur.WriteByte('\\')
						cur.WriteByte(s[i+1])
					}
					i += 2
					continue
				}
				if s[i] == '"' {
					closed = true
					i++
					break
				}
				cur.WriteByte(s[i])
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated quote")
			}
		case '\\':
			if i+1 >= len(s) {
				return nil, fmt.Errorf("trailing escape")
			}
			cur.WriteByte(s[i+1])
			i += 2
		default:
			cur.WriteByte(c)
			i++
		}
	}
	if inToken {
		fields = append(fields, cur.String())
	}
	return fields, nil
}

// hooks parses a space-separated list of executable hook paths from key.
func (c Config) hooks(key string) ([]string, error) {
	fields, err := splitFields(c[key])
	if err != nil {
		return nil, fmt.Errorf("invalid %s: %w", key, err)
	}
	for _, entry := range fields {
		if entry == "" {
			return nil, fmt.Errorf("invalid %s: empty hook path", key)
		}
		if strings.HasPrefix(entry, "-") {
			return nil, fmt.Errorf("invalid %s entry %q: hook entries must be executable paths without arguments", key, entry)
		}
	}
	return fields, nil
}

// backupDirs parses BACKUP_DIRS: space-separated <path>[:<tag>] entries.
// If no tag is given, the directory name is used.
func (c Config) backupDirs() ([]BackupDir, error) {
	fields, err := splitFields(c["BACKUP_DIRS"])
	if err != nil {
		return nil, fmt.Errorf("invalid BACKUP_DIRS: %w", err)
	}
	var dirs []BackupDir
	for _, entry := range fields {
		path, tag := entry, ""
		if i := strings.LastIndex(entry, ":"); i >= 0 && !strings.Contains(entry[i+1:], "/") {
			path, tag = entry[:i], entry[i+1:]
		}
		if path == "" {
			return nil, fmt.Errorf("invalid BACKUP_DIRS entry %q: empty path", entry)
		}
		path = filepath.Clean(path)
		if tag == "" {
			base := filepath.Base(path)
			switch base {
			case "/":
				tag = "root"
			case ".", "..":
				return nil, fmt.Errorf("invalid BACKUP_DIRS entry %q: specify an explicit tag", entry)
			default:
				tag = base
			}
		}
		dirs = append(dirs, BackupDir{Path: path, Tag: tag})
	}
	return dirs, nil
}
