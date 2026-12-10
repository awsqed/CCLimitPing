package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/wavever/CCLimitPing/internal/config"
	"github.com/wavever/CCLimitPing/internal/provider"
	"github.com/wavever/CCLimitPing/internal/scheduler"
)

func TestDefaultConfigSelectsBothProviders(t *testing.T) {
	cfg := config.Default()

	providers, err := selectProviders(cfg, "")
	if err != nil {
		t.Fatalf("selectProviders: %v", err)
	}
	if got, want := providerNames(providers), []string{"claude:default", "codex:default"}; !sameStrings(got, want) {
		t.Fatalf("enabled providers = %#v, want %#v", got, want)
	}

	targets, err := selectTargets(cfg, "")
	if err != nil {
		t.Fatalf("selectTargets: %v", err)
	}
	if got, want := targetNames(targets), []string{"claude:default", "codex:default"}; !sameStrings(got, want) {
		t.Fatalf("targets = %#v, want %#v", got, want)
	}
}

func TestDisabledProviderIsStillSelectableByKind(t *testing.T) {
	cfg := config.Default()
	cfg.Codex[0].Enabled = false

	providers, err := selectProviders(cfg, "codex")
	if err != nil {
		t.Fatalf("selectProviders: %v", err)
	}
	if got, want := providerNames(providers), []string{"codex:default"}; !sameStrings(got, want) {
		t.Fatalf("providers = %#v, want %#v", got, want)
	}

	targets, err := selectTargets(cfg, "codex")
	if err != nil {
		t.Fatalf("selectTargets: %v", err)
	}
	if got, want := targetNames(targets), []string{"codex:default"}; !sameStrings(got, want) {
		t.Fatalf("targets = %#v, want %#v", got, want)
	}
}

func TestUnknownProviderIsRejected(t *testing.T) {
	cfg := config.Default()

	if _, err := selectProviders(cfg, "nonesuch"); err == nil {
		t.Fatal("selectProviders succeeded on an unknown provider, want an error")
	} else if !strings.Contains(err.Error(), "claude, codex, opencode-go, or all") {
		t.Fatalf("selectProviders error = %v, want the valid provider list", err)
	}
	if _, err := selectTargets(cfg, "nonesuch"); err == nil {
		t.Fatal("selectTargets succeeded on an unknown provider, want an error")
	}
}

func TestMalformedAndUnknownAccountSelectors(t *testing.T) {
	cfg := config.Default()
	for _, selector := range []string{"claude:", "claude:Default", "cod ex:default", "opencode_go:default"} {
		if _, err := selectAccounts(cfg, selector); err == nil {
			t.Fatalf("selectAccounts(%q) succeeded, want an error", selector)
		}
	}
	if _, err := selectAccounts(cfg, "nonesuch:default"); err == nil || !strings.Contains(err.Error(), "unknown provider") {
		t.Fatalf("unknown kind error = %v", err)
	}
	if _, err := selectAccounts(cfg, "codex:work"); err == nil || !strings.Contains(err.Error(), "unknown account") {
		t.Fatalf("unknown account error = %v", err)
	}
}

func TestUnsupportedKindIsRejectedWhenRestricted(t *testing.T) {
	cfg := config.Default()
	if _, err := selectAccounts(cfg, "opencode-go:default", "claude", "codex"); err == nil || !strings.Contains(err.Error(), "unsupported provider") {
		t.Fatalf("error = %v, want unsupported provider", err)
	}
}

func TestOpenCodeGoIsDisabledByDefaultButSelectable(t *testing.T) {
	cfg := config.Default()
	if cfg.OpenCodeGo[0].Enabled {
		t.Fatal("opencode_go enabled in defaults")
	}
	providers, err := selectProviders(cfg, "opencode-go")
	if err != nil {
		t.Fatalf("selectProviders(opencode-go): %v", err)
	}
	if got, want := providerNames(providers), []string{"opencode-go:default"}; !sameStrings(got, want) {
		t.Fatalf("providers = %#v, want %#v", got, want)
	}
	targets, err := selectTargets(cfg, "opencode-go")
	if err != nil {
		t.Fatalf("selectTargets(opencode-go): %v", err)
	}
	if got, want := targetNames(targets), []string{"opencode-go:default"}; !sameStrings(got, want) {
		t.Fatalf("targets = %#v, want %#v", got, want)
	}
}

func TestMultipleAccountsSelectByKindAndFullID(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Codex = []config.AccountConfig{
		{Name: "one", CredentialDir: filepath.Join(dir, "one"), ProviderConfig: config.ProviderConfig{Enabled: true}},
		{Name: "two", CredentialDir: filepath.Join(dir, "two"), ProviderConfig: config.ProviderConfig{Enabled: true}},
	}

	providers, err := selectProviders(cfg, "codex")
	if err != nil {
		t.Fatalf("selectProviders(codex): %v", err)
	}
	if got, want := providerNames(providers), []string{"codex:one", "codex:two"}; !sameStrings(got, want) {
		t.Fatalf("providers = %#v, want %#v", got, want)
	}

	providers, err = selectProviders(cfg, "codex:two")
	if err != nil {
		t.Fatalf("selectProviders(codex:two): %v", err)
	}
	if got, want := providerNames(providers), []string{"codex:two"}; !sameStrings(got, want) {
		t.Fatalf("providers = %#v, want %#v", got, want)
	}
}

func TestExplicitCredentialDirIsSelected(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "claude")
	cfg := config.Default()
	cfg.Claude[0].CredentialDir = dir

	providers, err := selectProviders(cfg, "claude")
	if err != nil {
		t.Fatalf("selectProviders error = %v, want an explicit directory to work", err)
	}
	if got := providers[0].Account(); got.CredentialDir != dir || got.DefaultStore {
		t.Fatalf("account = %+v, want explicit dir %s", got, dir)
	}
}

func TestExplicitKindWithoutAccountsIsRejected(t *testing.T) {
	cfg := config.Default()
	cfg.Codex = nil

	_, err := selectProviders(cfg, "codex")
	if err == nil || !strings.Contains(err.Error(), "no codex accounts configured") {
		t.Fatalf("selectProviders error = %v, want the no-accounts error", err)
	}

	providers, err := selectProviders(cfg, "")
	if err != nil {
		t.Fatalf("selectProviders: %v", err)
	}
	if got, want := providerNames(providers), []string{"claude:default"}; !sameStrings(got, want) {
		t.Fatalf("providers = %#v, want %#v", got, want)
	}
}

func TestDisabledOnlyKindIsSkippedByImplicitSelection(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Claude = []config.AccountConfig{
		{Name: "one", CredentialDir: filepath.Join(dir, "one")},
		{Name: "two", CredentialDir: filepath.Join(dir, "two")},
	}

	providers, err := selectProviders(cfg, "")
	if err != nil {
		t.Fatalf("selectProviders: %v", err)
	}
	if got, want := providerNames(providers), []string{"codex:default"}; !sameStrings(got, want) {
		t.Fatalf("providers = %#v, want %#v", got, want)
	}
}

func TestImplicitSelectionWithEverythingDisabledIsAnError(t *testing.T) {
	cfg := config.Default()
	cfg.Claude[0].Enabled = false
	cfg.Codex[0].Enabled = false

	if _, err := selectProviders(cfg, ""); err == nil || !strings.Contains(err.Error(), "no providers enabled") {
		t.Fatalf("error = %v, want the empty-selection error", err)
	}
}

func TestMakeTargetReadsTheAccountConfig(t *testing.T) {
	cfg := config.Default()
	cfg.Codex[0].AlignStart = "2026-01-02T09:30:00Z"
	providers, err := selectProviders(cfg, "codex")
	if err != nil {
		t.Fatal(err)
	}
	target, err := makeTarget(providers[0])
	if err != nil {
		t.Fatal(err)
	}
	if target.Provider.Account().Key.String() != "codex:default" || target.AlignStart.Format("15:04") != "09:30" {
		t.Fatalf("target = %+v, want codex:default aligned 09:30", target)
	}
}

func providerNames(ps []provider.Provider) []string {
	names := make([]string, len(ps))
	for i, p := range ps {
		names[i] = p.Account().Key.String()
	}
	return names
}

func targetNames(targets []scheduler.Target) []string {
	names := make([]string, len(targets))
	for i, t := range targets {
		names[i] = t.Provider.Account().Key.String()
	}
	return names
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestSelectContinueAccount(t *testing.T) {
	cfg := config.Config{Claude: []config.AccountConfig{
		{Name: "a", CredentialDir: t.TempDir()},
		{Name: "b", CredentialDir: t.TempDir()},
	}}
	if _, err := selectContinueAccount(cfg, "claude"); err == nil ||
		!strings.Contains(err.Error(), "claude:a, claude:b") {
		t.Fatalf("bare kind error = %v, want both full IDs listed", err)
	}
	if _, err := selectContinueAccount(cfg, "claude:b"); err != nil {
		t.Fatalf("full ID: %v", err)
	}
	if _, err := selectContinueAccount(cfg, "all"); err == nil {
		t.Fatal("accepted all for continue")
	}
	if _, err := selectContinueAccount(cfg, "opencode-go:default"); err == nil ||
		!strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("opencode error = %v, want unsupported", err)
	}
}

func TestExplicitOpenCodeDirectoryIsRejectedBeforeSelection(t *testing.T) {
	cfg := config.Default()
	cfg.OpenCodeGo[0].CredentialDir = filepath.Join(t.TempDir(), "opencode-data")
	cfg.OpenCodeGo[0].Enabled = true
	for _, selector := range []string{"opencode-go", "opencode-go:default", ""} {
		if _, err := selectProviders(cfg, selector); err == nil ||
			!strings.Contains(err.Error(), "explicit OpenCode Go credential directories are disabled") {
			t.Fatalf("selector %q error = %v", selector, err)
		}
		if _, err := selectTargets(cfg, selector); err == nil ||
			!strings.Contains(err.Error(), "explicit OpenCode Go credential directories are disabled") {
			t.Fatalf("targets selector %q error = %v", selector, err)
		}
	}
}
