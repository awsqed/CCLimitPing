package provider

import (
	"context"
	"testing"

	"github.com/wavever/CCLimitPing/internal/activity"
	"github.com/wavever/CCLimitPing/internal/auth"
	"github.com/wavever/CCLimitPing/internal/config"
)

func fakeClaudeAgents(t *testing.T, out string, err error) {
	t.Helper()
	old := claudeAgentsOutput
	claudeAgentsOutput = func(context.Context, auth.ClaudeLocation) ([]byte, error) { return []byte(out), err }
	t.Cleanup(func() { claudeAgentsOutput = old })
}

const claudeAgentsSample = `[
  {"pid": 11, "cwd": "/a", "kind": "interactive", "sessionId": "d1fd8dec-48d7", "name": "clipboard", "status": "idle"},
  {"pid": 12, "id": "b6344a1d", "cwd": "/b", "kind": "background", "sessionId": "b6344a1d-9e83", "name": "", "status": "busy", "state": "working"}
]`

func TestClaudeActiveTaskIgnoresSessionListWithoutHooks(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // no hooks installed
	fakeClaudeAgents(t, claudeAgentsSample, nil)

	if _, active, err := NewClaude(testClaudeAccount(config.ProviderConfig{})).ActiveTask(context.Background()); active || err != nil {
		t.Fatalf("active=%t err=%v: without hooks a session list must not block the ping", active, err)
	}
}

func TestClaudeActiveTaskUsesHooks(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	key := config.AccountKey{Kind: "claude", Name: "default"}
	if err := activity.SetEnabled(key, true); err != nil {
		t.Fatal(err)
	}
	if err := activity.Mark(key, "sess-1", "UserPromptSubmit"); err != nil {
		t.Fatal(err)
	}
	desc, active, err := NewClaude(testClaudeAccount(config.ProviderConfig{})).ActiveTask(context.Background())
	if err != nil || !active || desc == "" {
		t.Fatalf("ActiveTask = %q, %t, %v; want the hook-marked session", desc, active, err)
	}
}

func TestClaudeActiveTaskWithoutHooksJustPings(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	if _, active, err := NewClaude(testClaudeAccount(config.ProviderConfig{})).ActiveTask(context.Background()); active || err != nil {
		t.Fatalf("active=%t err=%v: no hooks means no activity signal", active, err)
	}
}
