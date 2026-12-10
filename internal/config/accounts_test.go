package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseAccountKey(t *testing.T) {
	valid := map[string]AccountKey{
		"claude:work":        {Kind: "claude", Name: "work"},
		"codex:all":          {Kind: "codex", Name: "all"},
		"opencode-go:work-1": {Kind: "opencode-go", Name: "work-1"},
	}
	for input, want := range valid {
		got, err := ParseAccountKey(input)
		if err != nil {
			t.Fatalf("ParseAccountKey(%q): %v", input, err)
		}
		if got != want {
			t.Fatalf("ParseAccountKey(%q) = %+v, want %+v", input, got, want)
		}
	}

	for _, input := range []string{"", "claude", "all", "claude:", ":work", "claude:Work", "a:b:c", "claude:work/other"} {
		if _, err := ParseAccountKey(input); err == nil {
			t.Fatalf("ParseAccountKey(%q) accepted an invalid key", input)
		}
	}
}

func TestAccountKeyStringAndStatePath(t *testing.T) {
	key := AccountKey{Kind: "opencode-go", Name: "work"}
	if got, want := key.String(), "opencode-go:work"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
	root := filepath.Join("state", "root")
	if got, want := key.StatePath(root), filepath.Join(root, "opencode-go", "acct-work"); got != want {
		t.Fatalf("StatePath() = %q, want %q", got, want)
	}
}

func TestSingleEmptyNameBecomesDefault(t *testing.T) {
	cfg := Default()
	accounts, err := cfg.Accounts()
	if err != nil {
		t.Fatalf("Accounts: %v", err)
	}
	if got, want := accounts[0].Key, (AccountKey{Kind: "claude", Name: "default"}); got != want {
		t.Fatalf("claude key = %+v, want %+v", got, want)
	}
}

func TestNameErrors(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]struct {
		entries []AccountConfig
		want    string
	}{
		"missing name with multiple entries": {
			[]AccountConfig{
				{Name: "one", CredentialDir: filepath.Join(dir, "one")},
				{ProviderConfig: ProviderConfig{Enabled: true}},
			},
			"claude[2]: name is required",
		},
		"invalid character": {
			[]AccountConfig{{Name: "Work"}},
			"claude[1]: invalid account name \"Work\"",
		},
		"leading dash": {
			[]AccountConfig{{Name: "-work"}},
			"claude[1]: invalid account name",
		},
		"too long": {
			[]AccountConfig{{Name: strings.Repeat("a", 33)}},
			"claude[1]: invalid account name",
		},
		"duplicate name": {
			[]AccountConfig{
				{Name: "work", CredentialDir: filepath.Join(dir, "a")},
				{Name: "work", CredentialDir: filepath.Join(dir, "b")},
			},
			"claude[2]: duplicate account name \"work\"",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := Config{Claude: tc.entries}
			_, err := cfg.Accounts()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Accounts() error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestDuplicateNamesIncludeDisabledEntries(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Codex: []AccountConfig{
		{Name: "work", CredentialDir: filepath.Join(dir, "a"), ProviderConfig: ProviderConfig{Enabled: true}},
		{Name: "work", CredentialDir: filepath.Join(dir, "b"), ProviderConfig: ProviderConfig{Enabled: false}},
	}}
	if _, err := cfg.Accounts(); err == nil || !strings.Contains(err.Error(), "duplicate account name") {
		t.Fatalf("Accounts() error = %v, want a duplicate-name error", err)
	}
}

func TestSameNameAcrossKindsIsAllowed(t *testing.T) {
	cfg := Default()
	cfg.Codex[0].Name = "default"
	accounts, err := cfg.Accounts()
	if err != nil {
		t.Fatalf("Accounts: %v", err)
	}
	if got := accounts[0].Key.String(); got != "claude:default" {
		t.Fatalf("first account = %q", got)
	}
	if got := accounts[1].Key.String(); got != "codex:default" {
		t.Fatalf("second account = %q", got)
	}
}

func TestCredentialDirErrors(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]struct {
		entries []AccountConfig
		want    string
	}{
		"required with multiple entries": {
			[]AccountConfig{{Name: "one"}, {Name: "two", CredentialDir: filepath.Join(dir, "two")}},
			"claude[1]: credential_dir is required when a provider has multiple accounts",
		},
		"relative path": {
			[]AccountConfig{{Name: "one", CredentialDir: "relative/dir"}},
			"claude[1]: credential_dir \"relative/dir\" must be an absolute path",
		},
		"duplicate cleaned path": {
			[]AccountConfig{
				{Name: "one", CredentialDir: filepath.Join(dir, "a")},
				{Name: "two", CredentialDir: filepath.Join(dir, "a", ".")},
			},
			"claude[2]: credential_dir " + filepath.Join(dir, "a") + " is already used by claude:one",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := Config{Claude: tc.entries}
			_, err := cfg.Accounts()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Accounts() error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestSingletonUsesNativeStore(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	accounts, err := Default().Accounts()
	if err != nil {
		t.Fatalf("Accounts: %v", err)
	}
	byKind := map[string]Account{}
	for _, a := range accounts {
		byKind[a.Key.Kind] = a
	}
	if got, want := byKind["claude"].CredentialDir, filepath.Join(home, ".claude"); got != want || !byKind["claude"].DefaultStore {
		t.Fatalf("claude store = %q (default %t), want %q", got, byKind["claude"].DefaultStore, want)
	}
	if got, want := byKind["codex"].CredentialDir, filepath.Join(home, ".codex"); got != want || !byKind["codex"].DefaultStore {
		t.Fatalf("codex store = %q (default %t), want %q", got, byKind["codex"].DefaultStore, want)
	}
	oc := byKind["opencode-go"]
	if oc.CredentialDir != "" || !oc.DefaultStore {
		t.Fatalf("opencode-go store = %q (default %t), want the inherited data env", oc.CredentialDir, oc.DefaultStore)
	}
}

func TestExplicitCredentialDirIsCleanedAndKept(t *testing.T) {
	dir := t.TempDir()
	configured := filepath.Join(dir, "work", ".")
	cfg := Default()
	cfg.Claude[0].CredentialDir = configured

	accounts, err := cfg.Accounts()
	if err != nil {
		t.Fatalf("Accounts: %v", err)
	}
	if got, want := accounts[0].CredentialDir, filepath.Join(dir, "work"); got != want {
		t.Fatalf("CredentialDir = %q, want %q", got, want)
	}
	if accounts[0].DefaultStore {
		t.Fatal("an explicit credential directory marked as the default store")
	}
}

func TestMixedEnabledAndDisabledAccounts(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{
		Claude: []AccountConfig{
			{Name: "work", CredentialDir: filepath.Join(dir, "work"), ProviderConfig: ProviderConfig{Enabled: false}},
			{Name: "home", CredentialDir: filepath.Join(dir, "home"), ProviderConfig: ProviderConfig{Enabled: true}},
		},
	}
	accounts, err := cfg.Accounts()
	if err != nil {
		t.Fatalf("Accounts: %v", err)
	}
	if len(accounts) != 2 || accounts[0].Key.Name != "work" || accounts[1].Key.Name != "home" {
		t.Fatalf("accounts = %+v, want TOML order work, home", accounts)
	}
	if accounts[0].Enabled || !accounts[1].Enabled {
		t.Fatalf("enablement = %t/%t, want false/true", accounts[0].Enabled, accounts[1].Enabled)
	}
}

func TestAccountsDoesNotTouchTheFilesystem(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Claude: []AccountConfig{
		{Name: "one", CredentialDir: filepath.Join(dir, "missing-one")},
		{Name: "two", CredentialDir: filepath.Join(dir, "missing-two")},
	}}
	if _, err := cfg.Accounts(); err != nil {
		t.Fatalf("Accounts() stat'ed a missing directory: %v", err)
	}
}

func TestLoadAllowsMissingDirectories(t *testing.T) {
	path := useTempConfigDir(t)
	dir := t.TempDir()
	writeConfig(t, path, fmt.Sprintf(`
[[codex]]
name = "one"
credential_dir = %q

[[codex]]
name = "two"
credential_dir = %q
`, filepath.Join(dir, "missing-one"), filepath.Join(dir, "missing-two")))
	if _, err := Load(); err != nil {
		t.Fatalf("Load() rejected missing credential directories: %v", err)
	}
}

func TestLoadRejectsCredentialDirThatIsAFile(t *testing.T) {
	path := useTempConfigDir(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, path, fmt.Sprintf("[[claude]]\ncredential_dir = %q\n", file))

	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Fatalf("Load() error = %v, want a non-directory rejection", err)
	}
}

func TestLoadRejectsSymlinkAliasedStores(t *testing.T) {
	path := useTempConfigDir(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "shared")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias")
	if err := os.Symlink(target, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	writeConfig(t, path, fmt.Sprintf(`
[[codex]]
name = "one"
credential_dir = %q

[[codex]]
name = "two"
credential_dir = %q
`, target, alias))

	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "is the same directory as codex:one") {
		t.Fatalf("Load() error = %v, want the aliased-store rejection", err)
	}
}

func TestLoadRejectsInvalidAccountAlignStart(t *testing.T) {
	path := useTempConfigDir(t)
	writeConfig(t, path, `
[[claude]]
align_start = "tomorrow"
`)
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "claude:default: align_start") {
		t.Fatalf("Load() error = %v, want the account align_start error", err)
	}
}

func TestAccountsOrderIsKindThenTOMLOrder(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{
		OpenCodeGo: []AccountConfig{{Name: "oc", CredentialDir: filepath.Join(dir, "oc")}},
		Codex: []AccountConfig{
			{Name: "b", CredentialDir: filepath.Join(dir, "b")},
			{Name: "a", CredentialDir: filepath.Join(dir, "a")},
		},
		Claude: []AccountConfig{{Name: "c", CredentialDir: filepath.Join(dir, "c")}},
	}
	accounts, err := cfg.Accounts()
	if err != nil {
		t.Fatalf("Accounts: %v", err)
	}
	got := make([]string, len(accounts))
	for i, a := range accounts {
		got[i] = a.Key.String()
	}
	want := []string{"claude:c", "codex:b", "codex:a", "opencode-go:oc"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("accounts = %v, want %v", got, want)
	}
}

func TestLoadRejectsSiblingFilesAliasingTheSameTarget(t *testing.T) {
	cases := []struct {
		kind string
		file string
	}{
		{"claude", ".credentials.json"},
		{"claude", "settings.json"},
		{"codex", "auth.json"},
		{"codex", "hooks.json"},
	}
	for _, tc := range cases {
		t.Run(tc.kind+"/"+tc.file, func(t *testing.T) {
			path := useTempConfigDir(t)
			root := t.TempDir()
			one := filepath.Join(root, "one")
			two := filepath.Join(root, "two")
			for _, dir := range []string{one, two} {
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			target := filepath.Join(one, tc.file)
			if err := os.WriteFile(target, []byte("shared"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(two, tc.file)); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			tomlKey := tc.kind
			if tc.kind == "claude" {
				tomlKey = "claude"
			}
			writeConfig(t, path, fmt.Sprintf(`
[[%s]]
name = "one"
credential_dir = %q

[[%s]]
name = "two"
credential_dir = %q
`, tomlKey, one, tomlKey, two))

			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), "is the same file as") ||
				!strings.Contains(err.Error(), tc.kind+":one") {
				t.Fatalf("Load() error = %v, want the aliased %s rejection", err, tc.file)
			}
		})
	}
}
