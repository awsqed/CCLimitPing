package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wavever/CCLimitPing/internal/config"
)

func envValue(env []string, key string) (string, bool) {
	for _, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			return strings.TrimPrefix(kv, key+"="), true
		}
	}
	return "", false
}

func fakeOpenCodeBinary(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "spawned")
	path := filepath.Join(dir, "opencode")
	script := "#!/bin/sh\necho spawned >> " + marker + "\necho '{}'\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return marker
}

func TestOpenCodeGoRejectsExplicitDirectoriesBeforeSpawning(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	marker := fakeOpenCodeBinary(t)
	a := config.Account{
		Key:           config.AccountKey{Kind: "opencode-go", Name: "work"},
		CredentialDir: t.TempDir(),
	}
	p := NewOpenCodeGo(a)

	if _, err := p.ReadUsage(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "opencode-go:work") ||
		!strings.Contains(err.Error(), "explicit OpenCode Go credential directories are disabled") {
		t.Fatalf("ReadUsage error = %v, want the explicit-directory rejection", err)
	}
	if _, err := p.Trigger(context.Background(), false); err == nil ||
		!strings.Contains(err.Error(), "explicit OpenCode Go credential directories are disabled") {
		t.Fatalf("Trigger error = %v, want the explicit-directory rejection", err)
	}
	if _, err := os.Stat(filepath.Join(cache, "limitping")); !os.IsNotExist(err) {
		t.Fatalf("rejection created scratch space: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("rejection spawned opencode: %v", err)
	}
}

func TestOpenCodeGoScratchAndEnvironment(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)

	def := config.Account{Key: config.AccountKey{Kind: "opencode-go", Name: "default"}, DefaultStore: true}
	scratch, err := opencodeGoScratchFor(def)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(cache, "limitping", "opencode-go", "acct-default")
	if scratch.work != filepath.Join(root, "work") || scratch.config != filepath.Join(root, "config") ||
		scratch.state != filepath.Join(root, "state") || scratch.cache != filepath.Join(root, "cache") {
		t.Fatalf("scratch = %+v, want under %s", scratch, root)
	}
	info, err := os.Stat(scratch.config)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("config dir mode = %v, want 0700", info.Mode().Perm())
	}
	cfgInfo, err := os.Stat(filepath.Join(scratch.config, "opencode.json"))
	if err != nil {
		t.Fatal(err)
	}
	if cfgInfo.Mode().Perm() != 0o600 {
		t.Fatalf("opencode.json mode = %v, want 0600", cfgInfo.Mode().Perm())
	}

	base := []string{"XDG_DATA_HOME=/ambient/data", "XDG_STATE_HOME=/ambient/state", "XDG_CACHE_HOME=/ambient/cache",
		"OPENCODE_CONFIG=/ambient/config", "OPENCODE_CONFIG_CONTENT={}", "OPENCODE_CONFIG_PROJECT_DISABLE=1"}
	env := opencodeGoEnv(base, def, scratch)
	for _, key := range []string{"OPENCODE_CONFIG", "OPENCODE_CONFIG_CONTENT", "OPENCODE_CONFIG_PROJECT_DISABLE"} {
		if _, ok := envValue(env, key); ok {
			t.Fatalf("default %s was not stripped", key)
		}
	}
	if got, _ := envValue(env, "OPENCODE_CONFIG_DIR"); got != scratch.config {
		t.Fatalf("OPENCODE_CONFIG_DIR = %q", got)
	}
	for key, want := range map[string]string{"XDG_DATA_HOME": "/ambient/data", "XDG_STATE_HOME": "/ambient/state", "XDG_CACHE_HOME": "/ambient/cache"} {
		if got, _ := envValue(env, key); got != want {
			t.Fatalf("default %s = %q, want inherited %q", key, got, want)
		}
	}

	explicit := config.Account{
		Key:           config.AccountKey{Kind: "opencode-go", Name: "work"},
		CredentialDir: "/work/opencode-data",
	}
	workScratch := scratch
	env = opencodeGoEnv(base, explicit, workScratch)
	if got, _ := envValue(env, "XDG_DATA_HOME"); got != "/work/opencode-data" {
		t.Fatalf("explicit XDG_DATA_HOME = %q", got)
	}
	if got, _ := envValue(env, "XDG_STATE_HOME"); got != workScratch.state {
		t.Fatalf("explicit XDG_STATE_HOME = %q, want private state", got)
	}
	if got, _ := envValue(env, "XDG_CACHE_HOME"); got != workScratch.cache {
		t.Fatalf("explicit XDG_CACHE_HOME = %q, want private cache", got)
	}
}

func TestOpenCodeGoDryRunCreatesNoScratch(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	a := config.Account{Key: config.AccountKey{Kind: "opencode-go", Name: "default"}, DefaultStore: true}
	if _, err := NewOpenCodeGo(a).Trigger(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cache, "limitping")); !os.IsNotExist(err) {
		t.Fatalf("dry run created scratch space: %v", err)
	}
}

func TestOpenCodeGoDryRunStillRequiresAUsableCacheLocation(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", "relative-cache-dir")
	a := config.Account{Key: config.AccountKey{Kind: "opencode-go", Name: "default"}, DefaultStore: true}
	p := NewOpenCodeGo(a)
	base := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(base); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if _, err := p.Trigger(context.Background(), true); err == nil ||
		!strings.Contains(err.Error(), "locating the user cache directory") {
		t.Fatalf("dry-run Trigger error = %v, want the cache-location rejection", err)
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("dry run created scratch space: %v", entries)
	}
}
