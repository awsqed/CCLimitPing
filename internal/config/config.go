// Package config loads and validates limitping's TOML configuration.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/BurntSushi/toml"
)

// Duration is a time.Duration that (un)marshals from TOML as a string like
// "10s" so the config file stays human-friendly.
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalText(text []byte) error {
	v, err := time.ParseDuration(string(text))
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

func (d Duration) MarshalText() ([]byte, error) {
	return []byte(d.Duration.String()), nil
}

// ProviderConfig holds the per-provider knobs. ReasoningEffort applies to
// Codex-backed providers and is ignored by Claude.
type ProviderConfig struct {
	Enabled         bool     `toml:"enabled"`
	Prompt          string   `toml:"prompt"`
	ExtraArgs       []string `toml:"extra_args"`
	Model           string   `toml:"model"`
	ReasoningEffort string   `toml:"reasoning_effort"`
	AlignStart      string   `toml:"align_start"`
	// ContinuePrompt is the message injected into a proxied session
	// (`limitping continue <provider>`) when the 5h limit recovers.
	// Empty falls back to "continue".
	ContinuePrompt string `toml:"continue_prompt"`
	// AutoRedeem lets `watch` and `continue` spend a banked reset credit that is
	// about to lapse (a Codex reset credit or a Claude reset card). Off by
	// default: redeeming is irreversible.
	AutoRedeem bool `toml:"auto_redeem"`
	// ActiveHours restricts pings to a local-time range, e.g. "07:00-22:00".
	// Outside it, watch waits for the range to open again instead of starting
	// a window. Empty means no restriction.
	ActiveHours Hours `toml:"active_hours"`
}

// Config is the full configuration.
type Config struct {
	// WeeklyThreshold: skip pinging when the weekly window's utilization
	// (0..1) is at or above this value, until the weekly window resets.
	WeeklyThreshold float64 `toml:"weekly_threshold"`
	// ResetBuffer: wait this long after a window's reset time before pinging,
	// to be sure the window has actually rolled over.
	ResetBuffer Duration `toml:"reset_buffer"`
	// Notify: emit macOS notifications on ping success/failure/skip.
	Notify bool `toml:"notify"`
	// UsageDisplay controls the text status percentage: "used" preserves the raw
	// provider usage value; "remaining" shows the complement users see in some UIs.
	UsageDisplay string `toml:"usage_display"`
	// AlignStart is the global RFC3339 anchor for the first window, applied to
	// every provider that leaves its own align_start empty. Empty = start ASAP.
	AlignStart string `toml:"align_start"`
	// ActiveHours is the global local-time range (e.g. "07:00-22:00") applied
	// to every provider that leaves its own active_hours empty. The zero value
	// means no restriction.
	ActiveHours Hours `toml:"active_hours"`

	// Each kind is an array of accounts; TOML keys are the kind names and each
	// entry may name a login and its credential directory.
	Claude     []AccountConfig `toml:"claude"`
	Codex      []AccountConfig `toml:"codex"`
	OpenCodeGo []AccountConfig `toml:"opencode_go"`
}

// Default returns the built-in defaults used when no config file exists. Each
// kind starts as a single unnamed account, which Accounts resolves to
// "default".
func Default() Config {
	return Config{
		WeeklyThreshold: 0.99,
		ResetBuffer:     Duration{10 * time.Second},
		Notify:          true,
		UsageDisplay:    "used",
		Claude: []AccountConfig{{ProviderConfig: ProviderConfig{
			Enabled:        true,
			Prompt:         ".",
			Model:          "haiku",
			ExtraArgs:      []string{},
			ContinuePrompt: "continue",
		}}},
		Codex: []AccountConfig{{ProviderConfig: ProviderConfig{
			Enabled: true,
			Prompt:  "ok",
			// Empty means limitping picks the cheapest model in the Codex
			// catalog at ping time. Naming one here is what went stale when
			// OpenAI retired gpt-5.4-mini.
			Model:           "",
			ReasoningEffort: "low",
			ExtraArgs:       []string{},
			ContinuePrompt:  "continue",
		}}},
		OpenCodeGo: []AccountConfig{{ProviderConfig: ProviderConfig{
			// Opt-in: an existing install may have no opencode CLI or Go
			// subscription, and status must not fail for it.
			Enabled: false,
			Prompt:  "Do not perform any work. Reply with exactly: OK",
			// A large monthly allowance and a low price: a ping only has to be
			// billable, and it should not burn a scarce model's allowance.
			Model:          "opencode-go/deepseek-v4.1-flash",
			ExtraArgs:      []string{},
			ContinuePrompt: "continue",
		}}},
	}
}

// Dir returns limitping's config directory, honoring $XDG_CONFIG_HOME and
// falling back to ~/.config/limitping.
func Dir() (string, error) {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "limitping"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "limitping"), nil
}

// Path returns the absolute path of the config file.
func Path() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.toml"), nil
}

// rawConfig is the document's shape before per-account decoding: global keys
// decode over the defaults, while each provider is kept as a primitive so its
// entries can be decoded over a fresh copy of that kind's defaults.
type rawConfig struct {
	WeeklyThreshold float64  `toml:"weekly_threshold"`
	ResetBuffer     Duration `toml:"reset_buffer"`
	Notify          bool     `toml:"notify"`
	UsageDisplay    string   `toml:"usage_display"`
	AlignStart      string   `toml:"align_start"`
	ActiveHours     Hours    `toml:"active_hours"`

	Claude     toml.Primitive `toml:"claude"`
	Codex      toml.Primitive `toml:"codex"`
	OpenCodeGo toml.Primitive `toml:"opencode_go"`
}

// Load reads the config file, applying defaults for any missing fields. If the
// file does not exist, the full default config is returned.
func Load() (Config, error) {
	cfg := Default()
	path, err := Path()
	if err != nil {
		return cfg, err
	}
	switch _, err := os.Stat(path); {
	case errors.Is(err, os.ErrNotExist):
		// No file: the built-in defaults are the config.
	case err != nil:
		return cfg, err
	default:
		if err := decodeFile(path, &cfg); err != nil {
			return cfg, err
		}
	}
	// One exit path for both sources: inherit global scheduling values, then
	// validate the globals, the accounts, and finally what is on disk.
	cfg.applyGlobal()
	if err := cfg.validate(); err != nil {
		return cfg, err
	}
	accounts, err := cfg.Accounts()
	if err != nil {
		return cfg, err
	}
	if err := checkAccountStores(accounts); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func decodeFile(path string, cfg *Config) error {
	raw := rawConfig{
		WeeklyThreshold: cfg.WeeklyThreshold,
		ResetBuffer:     cfg.ResetBuffer,
		Notify:          cfg.Notify,
		UsageDisplay:    cfg.UsageDisplay,
		AlignStart:      cfg.AlignStart,
		ActiveHours:     cfg.ActiveHours,
	}
	md, err := toml.DecodeFile(path, &raw)
	if err != nil {
		return fmt.Errorf("parsing %s: %w", path, err)
	}
	cfg.WeeklyThreshold = raw.WeeklyThreshold
	cfg.ResetBuffer = raw.ResetBuffer
	cfg.Notify = raw.Notify
	cfg.UsageDisplay = raw.UsageDisplay
	cfg.AlignStart = raw.AlignStart
	cfg.ActiveHours = raw.ActiveHours

	defaults := Default()
	kinds := []struct {
		tomlKey string
		prim    toml.Primitive
		def     ProviderConfig
		target  *[]AccountConfig
	}{
		{"claude", raw.Claude, defaults.Claude[0].ProviderConfig, &cfg.Claude},
		{"codex", raw.Codex, defaults.Codex[0].ProviderConfig, &cfg.Codex},
		{"opencode_go", raw.OpenCodeGo, defaults.OpenCodeGo[0].ProviderConfig, &cfg.OpenCodeGo},
	}
	type pendingAccount struct {
		tomlKey string
		prims   []toml.Primitive
		def     ProviderConfig
		target  *[]AccountConfig
	}
	var pending []pendingAccount
	// Detect legacy tables before decoding any entry, so a shape problem is
	// reported as such rather than as a confusing field error elsewhere.
	for _, k := range kinds {
		if !md.IsDefined(k.tomlKey) {
			// Omitted kinds keep their built-in singleton.
			continue
		}
		prims, err := accountEntryPrimitives(&md, path, k.tomlKey, k.prim)
		if err != nil {
			return err
		}
		pending = append(pending, pendingAccount{k.tomlKey, prims, k.def, k.target})
	}
	for _, k := range pending {
		entries, err := decodeAccountEntries(&md, path, k.tomlKey, k.prims, k.def)
		if err != nil {
			return err
		}
		*k.target = entries
	}
	return nil
}

// accountEntryPrimitives checks that one provider value is an array of tables
// and returns its per-entry primitives.
func accountEntryPrimitives(md *toml.MetaData, path, tomlKey string, prim toml.Primitive) ([]toml.Primitive, error) {
	var shape any
	if err := md.PrimitiveDecode(prim, &shape); err != nil {
		return nil, fmt.Errorf("parsing %s: %s must be an array of tables", path, tomlKey)
	}
	switch shape.(type) {
	case map[string]any:
		return nil, fmt.Errorf("parsing %s: [%s] is no longer supported; change it to [[%s]] and add name = \"default\" (set credential_dir if you used a custom CLI directory)",
			path, tomlKey, tomlKey)
	case []map[string]any, []any:
		// An array of tables (written as [[kind]] or kind = [{...}]).
	default:
		return nil, fmt.Errorf("parsing %s: %s must be an array of tables", path, tomlKey)
	}

	var prims []toml.Primitive
	if err := md.PrimitiveDecode(prim, &prims); err != nil {
		return nil, fmt.Errorf("parsing %s: %s must be an array of tables", path, tomlKey)
	}
	return prims, nil
}

// decodeAccountEntries decodes an array of account tables over that kind's
// built-in defaults.
func decodeAccountEntries(md *toml.MetaData, path, tomlKey string, prims []toml.Primitive, def ProviderConfig) ([]AccountConfig, error) {
	entries := make([]AccountConfig, len(prims))
	for i, entryPrim := range prims {
		entry := AccountConfig{ProviderConfig: cloneProviderConfig(def)}
		if err := md.PrimitiveDecode(entryPrim, &entry); err != nil {
			return nil, fmt.Errorf("parsing %s: %s[%d]: %w", path, tomlKey, i+1, err)
		}
		entries[i] = entry
	}
	return entries, nil
}

// applyGlobal fills each account's unset scheduling options from the
// top-level values. An account that sets its own value keeps it.
func (c *Config) applyGlobal() {
	apply := func(entries []AccountConfig) {
		for i := range entries {
			if entries[i].AlignStart == "" {
				entries[i].AlignStart = c.AlignStart
			}
			if entries[i].ActiveHours.IsZero() {
				entries[i].ActiveHours = c.ActiveHours
			}
		}
	}
	apply(c.Claude)
	apply(c.Codex)
	apply(c.OpenCodeGo)
}

func (c Config) validate() error {
	if c.WeeklyThreshold < 0 || c.WeeklyThreshold > 1 {
		return fmt.Errorf("weekly_threshold must be between 0 and 1, got %v", c.WeeklyThreshold)
	}
	if c.ResetBuffer.Duration < 0 {
		return errors.New("reset_buffer must not be negative")
	}
	if c.UsageDisplay != "" && c.UsageDisplay != "used" && c.UsageDisplay != "remaining" {
		return fmt.Errorf("usage_display must be \"used\" or \"remaining\", got %q", c.UsageDisplay)
	}
	if c.AlignStart != "" {
		if _, err := time.Parse(time.RFC3339, c.AlignStart); err != nil {
			return fmt.Errorf("align_start: %w", err)
		}
	}
	return nil
}

// WriteDefault writes a commented default config to Path(). It refuses to
// overwrite an existing file unless force is true.
func WriteDefault(force bool) (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "config.toml")
	if !force {
		if _, err := os.Stat(path); err == nil {
			return path, fmt.Errorf("config already exists at %s (use --force to overwrite)", path)
		}
	}
	if err := os.WriteFile(path, []byte(defaultTOML), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

const defaultTOML = `# limitping configuration

# Skip pinging when the weekly window utilization (0..1) is at/above this,
# until the weekly window resets.
weekly_threshold = 0.99

# Wait this long after a window's reset before pinging (ensures rollover).
reset_buffer = "10s"

# Emit macOS notifications on ping success/failure/skip.
notify = true

# Text status percentage: "used" or "remaining".
usage_display = "used"

# Optional RFC3339 anchor for the first window, applied to every provider that
# leaves its own align_start empty; empty = start ASAP.
align_start = ""

# Global local-time range applied to every provider that leaves its own
# active_hours empty, e.g. "07:00-22:00"; empty = around the clock.
active_hours = ""

# Claude Code logins. Each [[claude]] entry is one account; repeat the table for
# more logins. A single entry may omit name (it becomes "default"); with two or
# more, every entry needs a unique name and a credential_dir holding that
# login's config directory (an absolute path).
[[claude]]
# name = "default"
# credential_dir = "/home/you/.claude-work"
enabled = true
prompt = "."
# Cheapest tier; triggering doesn't need a SOTA model and this avoids burning
# Sonnet/Opus budget (incl. the separate weekly Opus bucket). Alias or full id.
model = "haiku"
# Extra Claude CLI args. Headless/print-only flags such as -p, --print,
# --output-format, and --max-turns are ignored.
extra_args = []
# Optional RFC3339 anchor for the first window's phase; empty = inherit the
# global align_start (or start ASAP if that is empty too).
align_start = ""
# Only start windows inside this local-time range (start inclusive, end
# exclusive), e.g. "07:00-22:00"; empty = inherit the global active_hours (or
# around the clock if that is empty too). Outside it, watch waits for the next
# start instead of pinging.
active_hours = ""
# Message injected to resume a proxied session when the 5h limit recovers
# (limitping continue claude). Empty = "continue".
continue_prompt = "continue"
# Let watch/continue spend a Claude reset card that is about to lapse (within
# 24h with usage to reclaim, or in its final hour). Redeeming is irreversible;
# "limitping redeem claude" does it manually. See "limitping help redeem".
auto_redeem = false

# Codex logins. Each [[codex]] entry is one account; see the Claude section for
# name and credential_dir rules.
[[codex]]
# name = "default"
# credential_dir = "/home/you/.codex-work"
enabled = true
prompt = "ok"
# Model used to trigger a window. Empty = pick the cheapest one your plan
# offers, read from the Codex CLI's own catalog at ping time — a ping only has
# to be billable, so this stays correct as OpenAI retires and adds models.
# Name a model here to pin it (see ~/.codex/models_cache.json for the list).
model = ""
# "low" keeps the ping cheap; "minimal" is rejected when web_search/image_gen
# tools are enabled in your Codex config.
reasoning_effort = "low"
extra_args = []
# Optional RFC3339 anchor for the first window's phase; empty = inherit the
# global align_start (or start ASAP if that is empty too).
align_start = ""
# Only start windows inside this local-time range, e.g. "07:00-22:00"; empty =
# inherit the global active_hours (or around the clock if that is empty too).
active_hours = ""
# Message injected to resume a proxied session when the 5h limit recovers.
continue_prompt = "continue"
# Let watch/continue spend a banked reset credit that is about to lapse (within
# 24h with usage to reclaim, or in its final hour). Redeeming is irreversible;
# "limitping redeem" does it manually. See "limitping help redeem".
auto_redeem = false

# OpenCode Go logins. Each [[opencode_go]] entry is one account; see the Claude
# section for name and credential_dir rules. credential_dir is the account's
# XDG_DATA_HOME.
[[opencode_go]]
# name = "default"
# credential_dir = "/home/you/.local/share/opencode-work"
# Opt-in: requires the opencode CLI signed in to an OpenCode Console workspace
# with a Go, Go Plus or Go Teams subscription.
enabled = false
prompt = "Do not perform any work. Reply with exactly: OK"
# Any paid OpenCode Go model starts a window. This one has a large monthly
# allowance; a ping only has to be billable.
model = "opencode-go/deepseek-v4.1-flash"
# Extra "opencode run" args.
extra_args = []
# Optional RFC3339 anchor for the first window's phase; empty = inherit the
# global align_start (or start ASAP if that is empty too).
align_start = ""
# Only start windows inside this local-time range, e.g. "07:00-22:00"; empty =
# inherit the global active_hours (or around the clock if that is empty too).
active_hours = ""
`
