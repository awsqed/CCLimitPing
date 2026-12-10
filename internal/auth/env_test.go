package auth

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func envValue(env []string, key string) (string, bool) {
	for _, kv := range env {
		if len(kv) > len(key) && kv[:len(key)+1] == key+"=" {
			return kv[len(key)+1:], true
		}
	}
	return "", false
}

func TestClaudeEnvRoutesEachAccount(t *testing.T) {
	base := []string{"PATH=/bin", "CLAUDE_CONFIG_DIR=/ambient", "CLAUDE_SECURESTORAGE_CONFIG_DIR=/secure", "HOME=/home/me"}

	def := ClaudeEnv(base, ClaudeLocation{Dir: "/home/me/.claude", DefaultStore: true})
	if _, ok := envValue(def, "CLAUDE_CONFIG_DIR"); ok {
		t.Fatal("default store left CLAUDE_CONFIG_DIR set")
	}
	if _, ok := envValue(def, "CLAUDE_SECURESTORAGE_CONFIG_DIR"); ok {
		t.Fatal("default store left CLAUDE_SECURESTORAGE_CONFIG_DIR set")
	}
	if got, _ := envValue(def, "PATH"); got != "/bin" {
		t.Fatalf("PATH = %q, want the base value", got)
	}

	explicit := ClaudeEnv(base, ClaudeLocation{Dir: "/work/claude"})
	if got, _ := envValue(explicit, "CLAUDE_CONFIG_DIR"); got != "/work/claude" {
		t.Fatalf("explicit CLAUDE_CONFIG_DIR = %q", got)
	}
	if _, ok := envValue(explicit, "CLAUDE_SECURESTORAGE_CONFIG_DIR"); ok {
		t.Fatal("explicit store left the ambient secure-storage dir set")
	}
}

func TestCodexEnvAlwaysSetsCodexHome(t *testing.T) {
	base := []string{"CODEX_HOME=/ambient", "PATH=/bin"}
	env := CodexEnv(base, "/work/codex")
	if got, _ := envValue(env, "CODEX_HOME"); got != "/work/codex" {
		t.Fatalf("CODEX_HOME = %q", got)
	}
	if got, _ := envValue(env, "PATH"); got != "/bin" {
		t.Fatalf("PATH = %q", got)
	}
}

func TestOverrideEnvNeverMutatesItsBase(t *testing.T) {
	base := []string{"A=1", "B=2"}
	env := OverrideEnv(base, map[string]string{"C": "3"}, "A")
	if len(base) != 2 || base[0] != "A=1" || base[1] != "B=2" {
		t.Fatalf("base mutated: %v", base)
	}
	if _, ok := envValue(env, "A"); ok {
		t.Fatal("A was not unset")
	}
	if got, _ := envValue(env, "B"); got != "2" {
		t.Fatalf("B = %q", got)
	}
	if got, _ := envValue(env, "C"); got != "3" {
		t.Fatalf("C = %q", got)
	}
}

// A refresh writes back to the store it loaded from, never to the default
// store or a second candidate.
func TestClaudeRefreshWritesBackToTheExplicitSource(t *testing.T) {
	old := claudeKeychainEnabled
	claudeKeychainEnabled = false
	t.Cleanup(func() { claudeKeychainEnabled = old })

	home := t.TempDir()
	t.Setenv("HOME", home)
	ambient := filepath.Join(home, ".claude")
	if err := os.MkdirAll(ambient, 0o700); err != nil {
		t.Fatal(err)
	}
	ambientPath := filepath.Join(ambient, ".credentials.json")
	if err := os.WriteFile(ambientPath, []byte(`{"claudeAiOauth":{"accessToken":"ambient","refreshToken":"ambient"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, ".credentials.json")
	if err := os.WriteFile(path, []byte(`{"claudeAiOauth":{"accessToken":"at-old","refreshToken":"rt-old"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeRefreshEndpoint(t, func(*http.Request) (*http.Response, error) {
		return jsonResponse(200, `{"access_token":"at-new","refresh_token":"rt-new","expires_in":3600}`), nil
	})
	a := NewClaudeAuth(ClaudeLocation{Dir: dir})
	if _, err := a.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); !strings.Contains(got, "at-new") || !strings.Contains(got, "rt-new") {
		t.Fatalf("explicit credentials not written back: %s", got)
	}
	ambientData, err := os.ReadFile(ambientPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ambientData), "at-new") || !strings.Contains(string(ambientData), `"ambient"`) {
		t.Fatalf("ambient credentials changed: %s", ambientData)
	}
}

func TestFailedKeychainReloadKeepsTheLoadedSource(t *testing.T) {
	oldEnabled, oldRead := claudeKeychainEnabled, claudeKeychainRead
	claudeKeychainEnabled = true
	t.Cleanup(func() { claudeKeychainEnabled, claudeKeychainRead = oldEnabled, oldRead })

	claudeKeychainRead = func(string) ([]byte, string, bool) {
		return []byte(`{"claudeAiOauth":{"accessToken":"at-good","refreshToken":"rt-good"}}`), "account-good", true
	}
	a := NewClaudeAuth(ClaudeLocation{Dir: t.TempDir()})
	if _, err := a.Token(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a.source.account != "account-good" || a.access != "at-good" {
		t.Fatalf("loaded source/access = %q/%q", a.source.account, a.access)
	}

	claudeKeychainRead = func(string) ([]byte, string, bool) {
		return []byte(`{not json`), "account-other", true
	}
	if _, err := a.Reload(t.Context()); err == nil {
		t.Fatal("malformed reload succeeded")
	}
	if a.source.account != "account-good" {
		t.Fatalf("source account = %q, want the successfully loaded item", a.source.account)
	}
	if a.access != "at-good" {
		t.Fatalf("access = %q, want the previously loaded token", a.access)
	}
}
