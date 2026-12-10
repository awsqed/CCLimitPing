package cli

import (
	"strings"
	"testing"

	"github.com/wavever/CCLimitPing/internal/activity"
	"github.com/wavever/CCLimitPing/internal/config"
)

var (
	testClaudeKey = config.AccountKey{Kind: "claude", Name: "default"}
	testCodexKey  = config.AccountKey{Kind: "codex", Name: "default"}
)

func TestRecordHookEventRunningThenStop(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	recordHookEvent(strings.NewReader(`{"session_id":"s1","hook_event_name":"UserPromptSubmit"}`), "claude:default")
	if _, active, _ := activity.Active(testClaudeKey); !active {
		t.Fatal("UserPromptSubmit should mark the session active")
	}

	recordHookEvent(strings.NewReader(`{"session_id":"s1","hook_event_name":"Stop"}`), "claude:default")
	if _, active, _ := activity.Active(testClaudeKey); active {
		t.Fatal("Stop should clear the session")
	}
}

// A turn can end without Stop: Claude Code fires StopFailure when an API error
// (a usage limit, typically) ends it, and Codex fires Interrupt when the user
// cuts it short. Either must clear the session, not leave it "active" until the
// TTL runs out.
func TestRecordHookEventTurnEndsWithoutStop(t *testing.T) {
	for _, tc := range []struct {
		selector string
		key      config.AccountKey
		event    string
	}{
		{"claude:default", testClaudeKey, "StopFailure"},
		{"codex:default", testCodexKey, "Interrupt"},
		{"codex:default", testCodexKey, "SessionEnd"},
	} {
		t.Run(tc.selector+"/"+tc.event, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			recordHookEvent(strings.NewReader(`{"session_id":"s1","hook_event_name":"UserPromptSubmit"}`), tc.selector)
			recordHookEvent(strings.NewReader(`{"session_id":"s1","hook_event_name":"`+tc.event+`"}`), tc.selector)
			if _, active, _ := activity.Active(tc.key); active {
				t.Fatalf("%s should clear the session", tc.event)
			}
		})
	}
}

func TestRecordHookEventToleratesBadInput(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	// None of these should panic or mark anything active.
	recordHookEvent(strings.NewReader(""), "claude:default")
	recordHookEvent(strings.NewReader("not json"), "claude:default")
	recordHookEvent(strings.NewReader(`{"hook_event_name":"Notification"}`), "claude:default")
	recordHookEvent(strings.NewReader(`{"session_id":"s1","hook_event_name":"UserPromptSubmit"}`), "claude")
	recordHookEvent(strings.NewReader(`{"session_id":"s1","hook_event_name":"UserPromptSubmit"}`), "opencode-go:default")
	if _, active, _ := activity.Active(testClaudeKey); active {
		t.Fatal("bad/ignored input must not mark active")
	}
}
