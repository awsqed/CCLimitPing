package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wavever/CCLimitPing/internal/activity"
	"github.com/wavever/CCLimitPing/internal/config"
)

// isolatedHookConfigs points both CLIs' configs and limitping's own state at
// temp dirs, returning the Claude settings path.
func isolatedHookConfigs(t *testing.T) string {
	t.Helper()
	claude := t.TempDir()
	codex := t.TempDir()
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", root)
	dir := filepath.Join(root, "limitping")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := "[[claude]]\nname = \"default\"\ncredential_dir = \"" + claude + "\"\n" +
		"[[codex]]\nname = \"default\"\ncredential_dir = \"" + codex + "\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(claude, "settings.json")
}

func hookAccount(t *testing.T, kind string) config.Account {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := cfg.Accounts()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range accounts {
		if a.Key.Kind == kind {
			return a
		}
	}
	t.Fatalf("no %s account", kind)
	return config.Account{}
}

func TestCheckHooksStates(t *testing.T) {
	settings := isolatedHookConfigs(t)
	if state, _ := checkHooks(hookAccount(t, "claude")); state != hooksOff {
		t.Fatalf("fresh state = %v, want off", state)
	}

	if err := runHooks(&strings.Builder{}, "claude", true); err != nil {
		t.Fatal(err)
	}
	if state, path := checkHooks(hookAccount(t, "claude")); state != hooksOK || path != settings {
		t.Fatalf("after install = %v at %s, want ok at %s", state, path, settings)
	}

	// Another tool rewrites settings.json without our entries.
	if err := os.WriteFile(settings, []byte(`{"hooks":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if state, _ := checkHooks(hookAccount(t, "claude")); state != hooksMissing {
		t.Fatalf("after a rewrite = %v, want missing", state)
	}

	// An install from an older release: some events only.
	binPath, _ := os.Executable()
	_, spec, _ := providerHookSpec(hookAccount(t, "claude"), binPath)
	spec.events = spec.events[:2]
	if _, err := applyHooks(settings, spec, true); err != nil {
		t.Fatal(err)
	}
	if state, _ := checkHooks(hookAccount(t, "claude")); state != hooksOutdated {
		t.Fatalf("partial install = %v, want outdated", state)
	}
	if advice := hooksAdvice(enText, hookAccount(t, "claude")); !strings.Contains(advice, "limitping hooks install claude:default") {
		t.Fatalf("advice = %q", advice)
	}
}

func TestRefreshHooksOnlyTouchesEnabledProviders(t *testing.T) {
	settings := isolatedHookConfigs(t)
	codexHooks := filepath.Join(hookAccount(t, "codex").CredentialDir, "hooks.json")

	// Claude enabled but outdated; Codex never installed.
	if err := activity.SetEnabled(testClaudeKey, true); err != nil {
		t.Fatal(err)
	}
	if err := refreshHooks(&strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if state, _ := checkHooks(hookAccount(t, "claude")); state != hooksOK {
		t.Fatalf("claude after refresh = %v, want ok", state)
	}
	if _, err := os.Stat(settings); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(codexHooks); !os.IsNotExist(err) {
		t.Fatal("refresh installed hooks for a provider that never had them")
	}
}

func TestInstallReplacesALegacyBareRegistration(t *testing.T) {
	dir := t.TempDir()
	account := config.Account{Key: config.AccountKey{Kind: "codex", Name: "work"}, CredentialDir: dir}
	path := filepath.Join(dir, "hooks.json")
	legacy := map[string]any{"hooks": map[string]any{
		"UserPromptSubmit": []any{
			map[string]any{"matcher": "*", "hooks": []any{
				map[string]any{"type": "command", "command": "limitping hook codex"},
			}},
			map[string]any{"matcher": "foreign", "hooks": []any{
				map[string]any{"type": "command", "command": "other-tool notify"},
			}},
		},
	}}
	raw, _ := json.Marshal(legacy)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := applyHooks(path, codexSpec("limitping", account), true); err != nil {
		t.Fatal(err)
	}
	root, err := loadJSONObject(path)
	if err != nil {
		t.Fatal(err)
	}
	groups := eventGroups(t, root, "UserPromptSubmit")
	spec := codexSpec("limitping", account)
	ours, foreign := 0, 0
	for _, g := range groups {
		group := g.(map[string]any)
		if groupContainsOurs(group, spec.isOurs) {
			ours++
			handlers := group["hooks"].([]any)
			if len(handlers) != 1 || !spec.isOurs(handlers[0].(map[string]any)) {
				t.Fatalf("installed group = %v, want exactly our handler", group)
			}
		} else {
			foreign++
		}
	}
	if ours != 1 || foreign != 1 {
		t.Fatalf("groups = %d ours, %d foreign; want 1/1", ours, foreign)
	}
	if state, _ := checkHooks(account); state != hooksOutdated {
		// Only UserPromptSubmit is installed, so the file is partial.
		t.Fatalf("state = %v, want outdated for a partial registration", state)
	}
}

func TestCheckHooksTreatsAnotherAccountsRegistrationAsOutdated(t *testing.T) {
	dir := t.TempDir()
	other := config.Account{Key: config.AccountKey{Kind: "codex", Name: "other"}, CredentialDir: dir}
	path := filepath.Join(dir, "hooks.json")
	otherSpec := codexSpec("limitping", other)
	if _, err := applyHooks(path, otherSpec, true); err != nil {
		t.Fatal(err)
	}
	current := config.Account{Key: config.AccountKey{Kind: "codex", Name: "work"}, CredentialDir: dir}
	if state, _ := checkHooks(current); state != hooksOutdated {
		t.Fatalf("state = %v, want outdated for another account's registration", state)
	}
	if _, err := applyHooks(path, codexSpec("limitping", current), false); err != nil {
		t.Fatal(err)
	}
	if state, _ := checkHooks(current); state != hooksOff {
		t.Fatalf("state = %v, want off after uninstalling the other account's handler", state)
	}
}

func TestCodexHandlerRecognitionIsExact(t *testing.T) {
	spec := codexSpec("limitping", config.Account{Key: config.AccountKey{Kind: "codex", Name: "work"}})
	foreign := []string{
		"other-tool hook codex",
		"limitping hook codex:work --suffix",
		"limitping hook codex:work | tee",
		"limitping hook codex:work && true",
		"limitping hookwork codex:work",
		"limitping\thook codex:work",
		"limitping hook  codex:work",
		"limitping hook codex:work ",
		"limitping hook codex:work $(touch /tmp/x)",
		"limitping hook codex:work > /tmp/x",
		"limitping hook codex:work; rm /tmp/x",
		"limitping hook codex:work &",
		"limitping hook codex:work | cat",
		"limitping hook codex:work `cat /tmp/x`",
	}
	for _, command := range foreign {
		if spec.isOurs(map[string]any{"type": "command", "command": command}) {
			t.Fatalf("recognized foreign command %q", command)
		}
	}
	moved := map[string]any{"type": "command", "command": `"/moved/bin/limitping" hook codex:work`}
	if !spec.isOurs(moved) {
		t.Fatal("did not recognize a moved limitping binary as our registration")
	}
	if spec.isCurrent(moved) {
		t.Fatal("a moved /moved/bin/limitping must not count as the current binary")
	}
}

func TestRefreshHooksRepairsAPartialRegistrationEvenWithoutTheSentinel(t *testing.T) {
	isolatedHookConfigs(t)
	account := hookAccount(t, "claude")
	path, spec, err := providerHookSpec(account, "limitping")
	if err != nil {
		t.Fatal(err)
	}
	root := map[string]any{"hooks": map[string]any{}}
	hooks := root["hooks"].(map[string]any)
	for _, event := range spec.events[:2] {
		hooks[event] = []any{ourGroup(spec.handler)}
	}
	raw, _ := json.Marshal(root)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	// No sentinel: the user never enabled hooks, but a recognizable partial
	// registration means an older limitping did install them.
	if err := activity.SetEnabled(account.Key, false); err != nil {
		t.Fatal(err)
	}
	if state, _ := checkHooks(account); state != hooksOutdated {
		t.Fatalf("partial state = %v, want outdated", state)
	}
	if err := refreshHooks(&strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if state, _ := checkHooks(account); state != hooksOK {
		t.Fatalf("after refresh state = %v, want ok", state)
	}
	if _, err := os.Stat(filepath.Join(hookAccount(t, "codex").CredentialDir, "hooks.json")); !os.IsNotExist(err) {
		t.Fatal("refresh installed hooks that were never there")
	}
}

func TestRefreshRepairsRecognizedHandlersOnANonRequiredEvent(t *testing.T) {
	isolatedHookConfigs(t)
	account := hookAccount(t, "claude")
	path, spec, err := providerHookSpec(account, "limitping")
	if err != nil {
		t.Fatal(err)
	}
	root := map[string]any{"hooks": map[string]any{"OldEvent": []any{ourGroup(spec.handler)}}}
	raw, _ := json.Marshal(root)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	// No sentinel: this is a stale registration from another build/account, but
	// it is still a registration and refresh must repair it.
	if state, _ := checkHooks(account); state != hooksOutdated {
		t.Fatalf("state = %v, want outdated", state)
	}
	if err := refreshHooks(&strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if state, _ := checkHooks(account); state != hooksOK {
		t.Fatalf("state after refresh = %v, want ok", state)
	}
	root, err = loadJSONObject(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := root["hooks"].(map[string]any)["OldEvent"]; ok {
		t.Fatal("refresh did not remove the stale OldEvent registration")
	}
}

func TestHooksStatusWithoutAccountsSaysSo(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir, err := config.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("claude = []\ncodex = []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := runHooksStatus(context.Background(), &out, enText, "all"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), enText.hooksNoAccounts) {
		t.Fatalf("output = %q, want the no-accounts message", out.String())
	}
}
