package activity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wavever/CCLimitPing/internal/config"
)

// sandbox points config.Dir() at a temp dir so markers don't touch the real home.
func sandbox(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

var (
	claudeKey = config.AccountKey{Kind: "claude", Name: "default"}
	codexKey  = config.AccountKey{Kind: "codex", Name: "default"}
)

func TestMarkActiveClear(t *testing.T) {
	sandbox(t)

	if _, active, err := Active(claudeKey); err != nil || active {
		t.Fatalf("fresh provider: active=%v err=%v, want false/nil", active, err)
	}

	if err := Mark(claudeKey, "sess1", "UserPromptSubmit"); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	desc, active, err := Active(claudeKey)
	if err != nil || !active {
		t.Fatalf("after Mark: active=%v err=%v, want true/nil", active, err)
	}
	if desc == "" {
		t.Fatal("expected a non-empty description")
	}

	if err := Clear(claudeKey, "sess1"); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if _, active, _ := Active(claudeKey); active {
		t.Fatal("after Clear: want inactive")
	}
}

func TestClearMissingIsNoError(t *testing.T) {
	sandbox(t)
	if err := Clear(codexKey, "nope"); err != nil {
		t.Fatalf("Clear missing: %v", err)
	}
}

func TestConcurrentSessionsIndependent(t *testing.T) {
	sandbox(t)
	if err := Mark(claudeKey, "a", "PreToolUse"); err != nil {
		t.Fatal(err)
	}
	if err := Mark(claudeKey, "b", "PreToolUse"); err != nil {
		t.Fatal(err)
	}
	// One session ending must not mark the other idle.
	if err := Clear(claudeKey, "a"); err != nil {
		t.Fatal(err)
	}
	if _, active, _ := Active(claudeKey); !active {
		t.Fatal("session b still running; want active")
	}
}

func TestStaleMarkerPruned(t *testing.T) {
	sandbox(t)
	if err := Mark(claudeKey, "old", "PreToolUse"); err != nil {
		t.Fatal(err)
	}

	// Backdate the marker beyond the TTL.
	dir, err := sessionDir(claudeKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "old.json")
	stale := marker{Event: "PreToolUse", UpdatedAt: time.Now().Add(-activityTTL - time.Minute)}
	writeMarker(t, path, stale)

	if _, active, _ := Active(claudeKey); active {
		t.Fatal("stale marker should not count as active")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("stale marker should have been pruned")
	}
}

func TestStopEventMarkerIgnored(t *testing.T) {
	sandbox(t)
	// A marker whose recorded event is a stop event must not count as active
	// (defensive: Clear normally removes it first).
	dir, err := sessionDir(claudeKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMarker(t, filepath.Join(dir, "x.json"), marker{Event: "Stop", UpdatedAt: time.Now()})
	if _, active, _ := Active(claudeKey); active {
		t.Fatal("stop-event marker should not count as active")
	}
}

func TestEnabledSentinel(t *testing.T) {
	sandbox(t)
	if Enabled(claudeKey) {
		t.Fatal("not enabled before SetEnabled")
	}
	if err := SetEnabled(claudeKey, true); err != nil {
		t.Fatal(err)
	}
	if !Enabled(claudeKey) {
		t.Fatal("should be enabled after SetEnabled(true)")
	}
	if err := SetEnabled(claudeKey, false); err != nil {
		t.Fatal(err)
	}
	if Enabled(claudeKey) {
		t.Fatal("should be disabled after SetEnabled(false)")
	}
	// Idempotent removal.
	if err := SetEnabled(claudeKey, false); err != nil {
		t.Fatalf("SetEnabled(false) when absent: %v", err)
	}
}

func TestSanitize(t *testing.T) {
	cases := map[string]string{
		"abc-123_DEF": "abc-123_DEF",
		"../etc":      "etc",
		"a/b/c":       "c",
		"":            "default",
		"!@#$":        "default",
	}
	for in, want := range cases {
		if got := sanitize(in); got != want {
			t.Errorf("sanitize(%q) = %q, want %q", in, got, want)
		}
	}
}

func writeMarker(t *testing.T, path string, m marker) {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTheSameSessionIDInTwoAccountsIsIndependent(t *testing.T) {
	sandbox(t)
	work := config.AccountKey{Kind: "claude", Name: "work"}
	home := config.AccountKey{Kind: "claude", Name: "home"}
	if err := Mark(work, "shared", "UserPromptSubmit"); err != nil {
		t.Fatal(err)
	}
	if err := Mark(home, "shared", "UserPromptSubmit"); err != nil {
		t.Fatal(err)
	}
	if err := Clear(work, "shared"); err != nil {
		t.Fatal(err)
	}
	if _, active, _ := Active(work); active {
		t.Fatal("work should be idle after Clear")
	}
	if _, active, _ := Active(home); !active {
		t.Fatal("home must still be active; the same session id is per account")
	}
}
