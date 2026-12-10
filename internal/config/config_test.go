package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// useTempConfigDir points Dir() (via $XDG_CONFIG_HOME) and the native provider
// homes (via $HOME) at fresh temp dirs and returns the config file path inside
// the config dir.
func useTempConfigDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", t.TempDir())
	return filepath.Join(dir, "limitping", "config.toml")
}

func writeConfig(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadReturnsDefaultsWithoutFile(t *testing.T) {
	useTempConfigDir(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	def := Default()
	if cfg.WeeklyThreshold != def.WeeklyThreshold || cfg.UsageDisplay != def.UsageDisplay ||
		cfg.ResetBuffer.Duration != def.ResetBuffer.Duration || cfg.Notify != def.Notify {
		t.Fatalf("Load() = %+v, want defaults %+v", cfg, def)
	}
	accounts, err := cfg.Accounts()
	if err != nil {
		t.Fatalf("Accounts() error = %v", err)
	}
	got := make([]string, len(accounts))
	for i, a := range accounts {
		got[i] = a.Key.String()
	}
	if want := []string{"claude:default", "codex:default", "opencode-go:default"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("default accounts = %v, want %v", got, want)
	}
	if !accounts[0].Enabled || !accounts[1].Enabled || accounts[2].Enabled {
		t.Fatalf("default provider enablement = %t/%t/%t, want true/true/false",
			accounts[0].Enabled, accounts[1].Enabled, accounts[2].Enabled)
	}
	for _, a := range accounts {
		if !a.DefaultStore {
			t.Fatalf("%s does not use its native store by default", a.Key)
		}
	}
}

func TestLoadMergesPartialFileOverDefaults(t *testing.T) {
	path := useTempConfigDir(t)
	writeConfig(t, path, `
weekly_threshold = 0.5
reset_buffer = "30s"

[[claude]]
enabled = false
`)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.WeeklyThreshold != 0.5 {
		t.Fatalf("weekly_threshold = %v, want 0.5", cfg.WeeklyThreshold)
	}
	if cfg.ResetBuffer.Duration != 30*time.Second {
		t.Fatalf("reset_buffer = %v, want 30s", cfg.ResetBuffer.Duration)
	}
	if len(cfg.Claude) != 1 || cfg.Claude[0].Enabled {
		t.Fatal("claude enabled = true, want the file's false to win")
	}
	// Untouched fields keep their defaults. Compared against Default() rather
	// than literals so retiring a provider model doesn't break this test.
	def := Default()
	if cfg.Claude[0].Model != def.Claude[0].Model || cfg.Codex[0].Model != def.Codex[0].Model ||
		cfg.UsageDisplay != def.UsageDisplay {
		t.Fatalf("defaults not preserved: claude.model=%q codex.model=%q usage_display=%q",
			cfg.Claude[0].Model, cfg.Codex[0].Model, cfg.UsageDisplay)
	}
}

func TestLoadRejectsInvalidValues(t *testing.T) {
	cases := map[string]string{
		"weekly_threshold out of range": "weekly_threshold = 1.5",
		"negative reset_buffer":         `reset_buffer = "-5s"`,
		"unknown usage_display":         `usage_display = "percent"`,
		"malformed TOML":                "weekly_threshold = =",
	}
	for name, contents := range cases {
		t.Run(name, func(t *testing.T) {
			path := useTempConfigDir(t)
			writeConfig(t, path, contents)
			if _, err := Load(); err == nil {
				t.Fatalf("Load() accepted invalid config %q", contents)
			}
		})
	}
}

func TestLoadRejectsLegacyProviderTables(t *testing.T) {
	cases := []struct {
		tomlKey string
		body    string
	}{
		{"claude", "[claude]\nenabled = true\n"},
		{"codex", "[codex]\nenabled = true\n"},
		{"opencode_go", "[opencode_go]\nenabled = true\n"},
		// An inline table and dotted keys decode as a table too.
		{"claude", "claude = { enabled = true }\n"},
		{"codex", "codex.enabled = true\n"},
	}
	for _, tc := range cases {
		t.Run(tc.tomlKey+"/"+strings.TrimSpace(tc.body), func(t *testing.T) {
			path := useTempConfigDir(t)
			writeConfig(t, path, tc.body)
			_, err := Load()
			want := fmt.Sprintf(`parsing %s: [%s] is no longer supported; change it to [[%s]] and add name = "default" (set credential_dir if you used a custom CLI directory)`,
				path, tc.tomlKey, tc.tomlKey)
			if err == nil || err.Error() != want {
				t.Fatalf("Load() error = %v, want %q", err, want)
			}
		})
	}
}

func TestLoadRejectsNonArrayProviderValues(t *testing.T) {
	path := useTempConfigDir(t)
	writeConfig(t, path, `codex = "nope"`+"\n")
	_, err := Load()
	want := fmt.Sprintf("parsing %s: codex must be an array of tables", path)
	if err == nil || err.Error() != want {
		t.Fatalf("Load() error = %v, want %q", err, want)
	}
}

func TestLoadWrapsEntryDecodeErrors(t *testing.T) {
	path := useTempConfigDir(t)
	writeConfig(t, path, "[[claude]]\nenabled = \"yes\"\n")
	_, err := Load()
	if err == nil || !strings.HasPrefix(err.Error(), fmt.Sprintf("parsing %s: claude[1]: ", path)) {
		t.Fatalf("Load() error = %v, want a claude[1] entry decode error", err)
	}
}

func TestOmittedAndEmptyProviderArrays(t *testing.T) {
	path := useTempConfigDir(t)
	writeConfig(t, path, "claude = []\n")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(cfg.Claude) != 0 {
		t.Fatalf("claude entries = %d, want the explicit empty array to remove the kind", len(cfg.Claude))
	}
	if len(cfg.Codex) != 1 || len(cfg.OpenCodeGo) != 1 {
		t.Fatalf("omitted kinds = codex:%d opencode:%d, want their built-in singletons",
			len(cfg.Codex), len(cfg.OpenCodeGo))
	}
}

func TestExplicitZeroValuesSurviveDefaults(t *testing.T) {
	path := useTempConfigDir(t)
	writeConfig(t, path, `
[[claude]]
enabled = false
prompt = ""
extra_args = []

[[codex]]
extra_args = []
auto_redeem = false
`)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Claude[0].Enabled || cfg.Claude[0].Prompt != "" {
		t.Fatalf("claude zero values lost: %+v", cfg.Claude[0])
	}
	if cfg.Claude[0].ExtraArgs == nil || len(cfg.Claude[0].ExtraArgs) != 0 {
		t.Fatalf("claude extra_args = %#v, want an explicit empty slice", cfg.Claude[0].ExtraArgs)
	}
	if cfg.Codex[0].ExtraArgs == nil {
		t.Fatal("codex extra_args decoded as nil, want [] over the non-nil default")
	}
	if cfg.Codex[0].AutoRedeem {
		t.Fatal("explicit auto_redeem = false lost")
	}
	// Values the entry did not mention keep their default.
	if cfg.Claude[0].ContinuePrompt != "continue" {
		t.Fatalf("claude continue_prompt = %q, want the default", cfg.Claude[0].ContinuePrompt)
	}
}

func TestEntriesGetIndependentDefaults(t *testing.T) {
	dir := t.TempDir()
	path := useTempConfigDir(t)
	writeConfig(t, path, fmt.Sprintf(`
[[claude]]
name = "one"
credential_dir = %q
model = "sonnet"

[[claude]]
name = "two"
credential_dir = %q
`, filepath.Join(dir, "one"), filepath.Join(dir, "two")))

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Claude[0].Model != "sonnet" {
		t.Fatalf("first model = %q, want sonnet", cfg.Claude[0].Model)
	}
	if cfg.Claude[1].Model != Default().Claude[0].Model {
		t.Fatalf("second model = %q, want its own default", cfg.Claude[1].Model)
	}
	if !cfg.Claude[1].Enabled {
		t.Fatal("second entry's enabled default was not applied")
	}
}

func TestDurationRoundTrip(t *testing.T) {
	var d Duration
	if err := d.UnmarshalText([]byte("90m")); err != nil {
		t.Fatalf("UnmarshalText: %v", err)
	}
	if d.Duration != 90*time.Minute {
		t.Fatalf("parsed %v, want 90m", d.Duration)
	}
	out, err := d.MarshalText()
	if err != nil {
		t.Fatalf("MarshalText: %v", err)
	}
	if string(out) != "1h30m0s" {
		t.Fatalf("marshaled %q, want 1h30m0s", string(out))
	}
	if err := d.UnmarshalText([]byte("not-a-duration")); err == nil {
		t.Fatal("UnmarshalText accepted garbage")
	}
}

func TestLoadReadsActiveHours(t *testing.T) {
	path := useTempConfigDir(t)
	writeConfig(t, path, `
[[opencode_go]]
enabled = true
active_hours = "07:00-22:00"
`)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got := cfg.OpenCodeGo[0].ActiveHours.String(); got != "07:00-22:00" {
		t.Fatalf("opencode_go.active_hours = %q, want 07:00-22:00", got)
	}
	if !cfg.Claude[0].ActiveHours.IsZero() || !cfg.Codex[0].ActiveHours.IsZero() {
		t.Fatal("active_hours leaked into another provider")
	}
}

func TestGlobalSchedulingOptionsApplyToProviders(t *testing.T) {
	path := useTempConfigDir(t)
	writeConfig(t, path, `
align_start = "2030-01-01T00:00:00Z"
active_hours = "07:00-22:00"

[[claude]]
align_start = "2031-01-01T00:00:00Z"

[[codex]]
active_hours = "08:00-21:00"
`)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Claude[0].AlignStart != "2031-01-01T00:00:00Z" {
		t.Fatalf("claude.align_start = %q, want the provider's own value", cfg.Claude[0].AlignStart)
	}
	if got := cfg.Claude[0].ActiveHours.String(); got != "07:00-22:00" {
		t.Fatalf("claude.active_hours = %q, want the global range", got)
	}
	if cfg.Codex[0].AlignStart != "2030-01-01T00:00:00Z" {
		t.Fatalf("codex.align_start = %q, want the global anchor", cfg.Codex[0].AlignStart)
	}
	if got := cfg.Codex[0].ActiveHours.String(); got != "08:00-21:00" {
		t.Fatalf("codex.active_hours = %q, want the provider's own range", got)
	}
	if cfg.OpenCodeGo[0].AlignStart != "2030-01-01T00:00:00Z" {
		t.Fatalf("opencode_go.align_start = %q, want the global anchor", cfg.OpenCodeGo[0].AlignStart)
	}
	if got := cfg.OpenCodeGo[0].ActiveHours.String(); got != "07:00-22:00" {
		t.Fatalf("opencode_go.active_hours = %q, want the global range", got)
	}
}

func TestLoadRejectsInvalidGlobalAlignStart(t *testing.T) {
	path := useTempConfigDir(t)
	writeConfig(t, path, `align_start = "tomorrow"`)
	if _, err := Load(); err == nil {
		t.Fatal("Load() accepted an invalid global align_start")
	}
}

func TestLoadRejectsInvalidActiveHours(t *testing.T) {
	path := useTempConfigDir(t)
	writeConfig(t, path, `
[[opencode_go]]
active_hours = "22:00-07:00"
`)
	if _, err := Load(); err == nil {
		t.Fatal("Load() accepted an overnight active_hours range")
	}
}

func TestOpenCodeGoIsOptIn(t *testing.T) {
	def := Default()
	if def.OpenCodeGo[0].Enabled {
		t.Fatal("opencode_go.enabled defaults to true; an install without the CLI would fail status")
	}
	if def.OpenCodeGo[0].Model == "" {
		t.Fatal("opencode_go.model default is empty")
	}

	path := useTempConfigDir(t)
	writeConfig(t, path, `
[[opencode_go]]
enabled = true
model = "opencode-go/glm-5.3-flash"
prompt = "hi"
`)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	entry := cfg.OpenCodeGo[0]
	if !entry.Enabled || entry.Model != "opencode-go/glm-5.3-flash" || entry.Prompt != "hi" {
		t.Fatalf("opencode_go = %+v, want the file's values", entry)
	}
}

func TestCodexExtraArgsDefaultIsNonNilSlice(t *testing.T) {
	def := Default()
	if def.Codex[0].ExtraArgs == nil {
		t.Fatal("codex extra_args default is nil, want an empty slice")
	}
	// Decoding an entry that omits extra_args must preserve the non-nil default.
	path := useTempConfigDir(t)
	writeConfig(t, path, "[[codex]]\nprompt = \"ok\"\n")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Codex[0].ExtraArgs == nil {
		t.Fatal("decoded codex extra_args is nil, want []")
	}
}

func TestDefaultConfigValidates(t *testing.T) {
	if err := Default().validate(); err != nil {
		t.Fatalf("Default() fails its own validation: %v", err)
	}
}

func TestDefaultTemplateMatchesMissingConfig(t *testing.T) {
	path := useTempConfigDir(t)

	got, err := WriteDefault(false)
	if err != nil {
		t.Fatalf("WriteDefault: %v", err)
	}
	if got != path {
		t.Fatalf("WriteDefault path = %q, want %q", got, path)
	}

	fromTemplate, err := Load()
	if err != nil {
		t.Fatalf("Load() of written default: %v", err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	noConfig, err := Load()
	if err != nil {
		t.Fatalf("Load() without a file: %v", err)
	}

	if !reflect.DeepEqual(fromTemplate, noConfig) {
		t.Fatalf("template config diverged from no config:\ntemplate: %#v\nmissing:  %#v",
			fromTemplate, noConfig)
	}
	if fromTemplate.Codex[0].ExtraArgs == nil {
		t.Fatal("template codex extra_args decoded as nil")
	}
}

func TestWriteDefaultRefusesOverwrite(t *testing.T) {
	useTempConfigDir(t)

	if _, err := WriteDefault(false); err != nil {
		t.Fatalf("first WriteDefault: %v", err)
	}
	if _, err := WriteDefault(false); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("second WriteDefault error = %v, want refusal without --force", err)
	}
	if _, err := WriteDefault(true); err != nil {
		t.Fatalf("WriteDefault(force) error = %v, want overwrite to succeed", err)
	}
}
