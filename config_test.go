package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "restic.env")
	content := `# comment
export RESTIC_REPOSITORY=/backup/restic
	export	BACKUP_TAG=nightly # inline comment

BACKUP_DIRS="/var/www/a.com:a /var/www/b.com/public/  /etc:"
BACKUP_SCHEDULE='*-*-* 03:30:00' # comment after quote
URL=https://example.com/#fragment
QUOTED_HASH="value # not a comment" # trailing comment
ONLY_COMMENT=# ignored
EMPTY=
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}

	if got := cfg["RESTIC_REPOSITORY"]; got != "/backup/restic" {
		t.Errorf("RESTIC_REPOSITORY = %q", got)
	}
	if got := cfg["BACKUP_TAG"]; got != "nightly" {
		t.Errorf("BACKUP_TAG = %q", got)
	}
	if got := cfg["BACKUP_SCHEDULE"]; got != "*-*-* 03:30:00" {
		t.Errorf("BACKUP_SCHEDULE = %q", got)
	}
	if got := cfg["URL"]; got != "https://example.com/#fragment" {
		t.Errorf("URL = %q", got)
	}
	if got := cfg["QUOTED_HASH"]; got != "value # not a comment" {
		t.Errorf("QUOTED_HASH = %q", got)
	}
	if got := cfg["ONLY_COMMENT"]; got != "" {
		t.Errorf("ONLY_COMMENT = %q, want empty", got)
	}
	if got := cfg.get("EMPTY", "def"); got != "def" {
		t.Errorf("get(EMPTY) = %q, want default", got)
	}

	want := []BackupDir{
		{"/var/www/a.com", "a"},
		{"/var/www/b.com/public", "public"},
		{"/etc", "etc"},
	}
	gotDirs, err := cfg.backupDirs()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotDirs, want) {
		t.Errorf("backupDirs() = %v, want %v", gotDirs, want)
	}
}

func TestLoadConfigErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
	}{
		{"invalid_line", "NOT A PAIR\n"},
		{"empty_key", "=value\n"},
		{"empty_export_key", "export =value\n"},
		{"unterminated_quote", "FOO=\"bar\n"},
		{"unterminated_escaped_quote", "FOO=\"bar\\\"\n"},
		{"unterminated_trailing_backslash", "FOO=\"bar\\\n"},
		{"trailing_after_quote", "FOO=\"bar\" baz\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "restic.env")
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := loadConfig(path); err == nil {
				t.Errorf("expected error for %s", tc.name)
			}
		})
	}
}

func TestLoadConfigQuotesAndEscapes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "restic.env")
	content := `DOUBLE_ESCAPED="a\"b\\c\nd" # inline
SINGLE_LITERAL='a\"b\\c'
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cfg["DOUBLE_ESCAPED"], `a"b\c\nd`; got != want {
		t.Errorf("DOUBLE_ESCAPED = %q, want %q", got, want)
	}
	if got, want := cfg["SINGLE_LITERAL"], `a\"b\\c`; got != want {
		t.Errorf("SINGLE_LITERAL = %q, want %q", got, want)
	}
}

func TestBackupDirsEdgeCases(t *testing.T) {
	cfg := Config{"BACKUP_DIRS": `/ /mnt/a:b/data /var/log/:logs .:dot "/var/www/my site":mysite`}
	got, err := cfg.backupDirs()
	if err != nil {
		t.Fatal(err)
	}
	want := []BackupDir{
		{"/", "root"},
		{"/mnt/a:b/data", "data"},
		{"/var/log", "logs"},
		{".", "dot"},
		{"/var/www/my site", "mysite"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("backupDirs() = %v, want %v", got, want)
	}

	for _, bad := range []string{":tag", ".", "..", `"/unterminated`} {
		if _, err := (Config{"BACKUP_DIRS": bad}).backupDirs(); err == nil {
			t.Errorf("expected error for BACKUP_DIRS=%q", bad)
		}
	}
}

func TestConfigEnvironAndPassword(t *testing.T) {
	t.Setenv("RESTIC_TEST_OVERRIDE", "from-os")
	t.Setenv("RESTIC_PASSWORD", "")
	t.Setenv("RESTIC_PASSWORD_FILE", "")
	t.Setenv("RESTIC_PASSWORD_COMMAND", "")

	cfg := Config{
		"RESTIC_TEST_OVERRIDE": "from-cfg",
		"ZZZ_KEY":              "1",
		"AAA_KEY":              "2",
	}

	var matches []string
	for _, e := range cfg.environ() {
		if strings.HasPrefix(e, "RESTIC_TEST_OVERRIDE=") {
			matches = append(matches, e)
		}
	}
	if !reflect.DeepEqual(matches, []string{"RESTIC_TEST_OVERRIDE=from-cfg"}) {
		t.Errorf("environ override matches = %v", matches)
	}

	if cfg.hasPassword() {
		t.Error("expected hasPassword() == false")
	}
	for _, key := range []string{"RESTIC_PASSWORD", "RESTIC_PASSWORD_FILE", "RESTIC_PASSWORD_COMMAND"} {
		c := Config{key: "secret"}
		if !c.hasPassword() {
			t.Errorf("expected hasPassword() == true when %s is set", key)
		}
	}

	t.Setenv("RESTIC_PASSWORD", "env-secret")
	if !(Config{}).hasPassword() {
		t.Error("expected hasPassword() == true from process environment")
	}
	if (Config{"RESTIC_PASSWORD": ""}).hasPassword() {
		t.Error("expected explicit empty RESTIC_PASSWORD in config to override process environment")
	}
}

func TestConfigHooks(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cfg     Config
		want    []string
		wantErr bool
	}{
		{"unset", Config{}, nil, false},
		{"empty", Config{"BEFORE_HOOKS": ""}, nil, false},
		{"whitespace", Config{"BEFORE_HOOKS": "   \t  "}, nil, false},
		{"single", Config{"BEFORE_HOOKS": "/etc/restic/pre.sh"}, []string{"/etc/restic/pre.sh"}, false},
		{"multiple_and_relative", Config{"BEFORE_HOOKS": "/etc/restic/a.sh  ./local-hook.sh\t/usr/local/bin/b"}, []string{"/etc/restic/a.sh", "./local-hook.sh", "/usr/local/bin/b"}, false},
		{"quoted_spaces", Config{"BEFORE_HOOKS": `"/opt/my hooks/pre.sh" '/opt/other hooks/post.sh' /etc/hook\ with\ spaces.sh`}, []string{"/opt/my hooks/pre.sh", "/opt/other hooks/post.sh", "/etc/hook with spaces.sh"}, false},
		{"double_quoted_escapes", Config{"BEFORE_HOOKS": `"/opt/a\"b/hook.sh"`}, []string{`/opt/a"b/hook.sh`}, false},
		{"unterminated_quote", Config{"BEFORE_HOOKS": `"/opt/my hooks/pre.sh`}, nil, true},
		{"empty_quoted", Config{"BEFORE_HOOKS": `""`}, nil, true},
		{"flag_rejected", Config{"BEFORE_HOOKS": "/etc/restic/pre.sh --flag"}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.cfg.hooks("BEFORE_HOOKS")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) == 0 && len(tc.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("hooks() = %v, want %v", got, tc.want)
			}
		})
	}
}
