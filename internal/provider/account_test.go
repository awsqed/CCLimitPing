package provider

import (
	"os"
	"path/filepath"

	"github.com/wavever/CCLimitPing/internal/config"
)

// testClaudeAccount builds the default test account, routed like the fixtures:
// CLAUDE_CONFIG_DIR when the test set it, else the native ~/.claude store.
func testClaudeAccount(pc config.ProviderConfig) config.Account {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return config.Account{
			Key:            config.AccountKey{Kind: "claude", Name: "default"},
			CredentialDir:  dir,
			ProviderConfig: pc,
		}
	}
	home, _ := os.UserHomeDir()
	return config.Account{
		Key:            config.AccountKey{Kind: "claude", Name: "default"},
		CredentialDir:  filepath.Join(home, ".claude"),
		DefaultStore:   true,
		ProviderConfig: pc,
	}
}

func testCodexAccount(pc config.ProviderConfig) config.Account {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		dir, _ := os.UserHomeDir()
		home = filepath.Join(dir, ".codex")
	}
	return config.Account{
		Key:            config.AccountKey{Kind: "codex", Name: "default"},
		CredentialDir:  home,
		ProviderConfig: pc,
	}
}

func testOpenCodeAccount(pc config.ProviderConfig, name string) config.Account {
	return config.Account{
		Key:            config.AccountKey{Kind: "opencode-go", Name: name},
		DefaultStore:   name == "default",
		ProviderConfig: pc,
	}
}
