package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// A provider is a kind of CLI (claude, codex, opencode-go); each configured
// login of that kind is an account instance identified by kind:name.
const (
	kindClaude     = "claude"
	kindCodex      = "codex"
	kindOpenCodeGo = "opencode-go"
)

// accountNamePattern is the spelling accepted for an account name. Names are
// used in state paths, so they stay lowercase and separator-free.
const accountNamePattern = `^[a-z0-9][a-z0-9_-]{0,31}$`

var accountNameRE = regexp.MustCompile(accountNamePattern)

// AccountConfig is one entry of a provider's TOML array of tables
// ([[claude]], [[codex]], [[opencode_go]]). ProviderConfig is embedded so its
// fields stay flat in the TOML entry.
type AccountConfig struct {
	Name          string `toml:"name"`
	CredentialDir string `toml:"credential_dir"`
	ProviderConfig
}

// AccountKey identifies one configured account: its provider kind and name.
type AccountKey struct {
	Kind string
	Name string
}

// ParseAccountKey parses a full kind:name account ID. The unqualified "all"
// selector is not an account key.
func ParseAccountKey(s string) (AccountKey, error) {
	kind, name, ok := strings.Cut(s, ":")
	if !ok || kind == "" || name == "" {
		return AccountKey{}, fmt.Errorf("invalid account key %q: want kind:name", s)
	}
	if !accountNameRE.MatchString(name) {
		return AccountKey{}, fmt.Errorf("invalid account key %q: invalid account name %q (must match %s)", s, name, accountNamePattern)
	}
	return AccountKey{Kind: kind, Name: name}, nil
}

// String renders the full account ID, kind:name.
func (k AccountKey) String() string {
	return k.Kind + ":" + k.Name
}

// StatePath is where persistent state for this account lives under root. No
// component of the returned path contains a colon.
func (k AccountKey) StatePath(root string) string {
	return filepath.Join(root, k.Kind, "acct-"+k.Name)
}

// Account is a resolved account: its identity, the credential store it reads
// and writes, and its effective provider options.
type Account struct {
	Key           AccountKey
	CredentialDir string
	// DefaultStore is true when the account uses its kind's native credential
	// directory (or, for OpenCode Go, the inherited data environment) rather
	// than a configured credential_dir.
	DefaultStore bool
	ProviderConfig
}

// kindEntries pairs a TOML key with the internal kind spelling and its
// configured entries.
type kindEntries struct {
	tomlKey string
	kind    string
	entries []AccountConfig
}

func (c Config) kindEntries() []kindEntries {
	return []kindEntries{
		{tomlKey: "claude", kind: kindClaude, entries: c.Claude},
		{tomlKey: "codex", kind: kindCodex, entries: c.Codex},
		{tomlKey: "opencode_go", kind: kindOpenCodeGo, entries: c.OpenCodeGo},
	}
}

// Accounts resolves and validates every configured entry, in Claude, Codex,
// OpenCode Go order and in TOML order within a kind. It checks configured
// values and duplicate cleaned paths but does not touch the filesystem; Load
// performs the filesystem checks.
func (c Config) Accounts() ([]Account, error) {
	var accounts []Account
	for _, g := range c.kindEntries() {
		seenNames := map[string]int{}
		seenDirs := map[string]string{}
		for i, entry := range g.entries {
			index := i + 1
			name, err := resolveAccountName(g.tomlKey, g.entries, i)
			if err != nil {
				return nil, err
			}
			if prev, ok := seenNames[name]; ok {
				return nil, fmt.Errorf("%s[%d]: duplicate account name %q (already used by %s[%d])",
					g.tomlKey, index, name, g.tomlKey, prev)
			}
			seenNames[name] = index

			key := AccountKey{Kind: g.kind, Name: name}
			dir, defaultStore, err := resolveCredentialDir(g, entry, index)
			if err != nil {
				return nil, err
			}
			if dir != "" && !defaultStore {
				if prev, ok := seenDirs[dir]; ok {
					return nil, fmt.Errorf("%s[%d]: credential_dir %s is already used by %s",
						g.tomlKey, index, dir, prev)
				}
				seenDirs[dir] = key.String()
			}
			if entry.AlignStart != "" {
				if _, err := time.Parse(time.RFC3339, entry.AlignStart); err != nil {
					return nil, fmt.Errorf("%s: align_start: %w", key, err)
				}
			}
			accounts = append(accounts, Account{
				Key:            key,
				CredentialDir:  dir,
				DefaultStore:   defaultStore,
				ProviderConfig: cloneProviderConfig(entry.ProviderConfig),
			})
		}
	}
	return accounts, nil
}

// resolveAccountName applies the implicit default name and validates the
// spelling against the other entries of the same kind.
func resolveAccountName(tomlKey string, entries []AccountConfig, i int) (string, error) {
	name := entries[i].Name
	if name == "" {
		if len(entries) == 1 {
			return "default", nil
		}
		return "", fmt.Errorf("%s[%d]: name is required when a provider has multiple accounts", tomlKey, i+1)
	}
	if !accountNameRE.MatchString(name) {
		return "", fmt.Errorf("%s[%d]: invalid account name %q (must match %s)", tomlKey, i+1, name, accountNamePattern)
	}
	return name, nil
}

// resolveCredentialDir validates credential_dir and resolves the native
// directory a default-store account uses. A missing directory is allowed; only
// Load checks what is on disk.
func resolveCredentialDir(g kindEntries, entry AccountConfig, index int) (string, bool, error) {
	if entry.CredentialDir != "" {
		if !filepath.IsAbs(entry.CredentialDir) {
			return "", false, fmt.Errorf("%s[%d]: credential_dir %q must be an absolute path",
				g.tomlKey, index, entry.CredentialDir)
		}
		return filepath.Clean(entry.CredentialDir), false, nil
	}
	if len(g.entries) > 1 {
		return "", false, fmt.Errorf("%s[%d]: credential_dir is required when a provider has multiple accounts",
			g.tomlKey, index)
	}
	// A singleton with no configured directory is that kind's native login.
	switch g.kind {
	case kindClaude, kindCodex:
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false, fmt.Errorf("%s[%d]: resolving the native credential directory: %w", g.tomlKey, index, err)
		}
		leaf := ".claude"
		if g.kind == kindCodex {
			leaf = ".codex"
		}
		return filepath.Join(home, leaf), true, nil
	default:
		// OpenCode Go's default login keeps the inherited XDG data store, whose
		// path is not a credential directory limitping manages.
		return "", true, nil
	}
}

// cloneProviderConfig copies a kind's built-in options for one entry. Slices are
// cloned so entries never share storage, and [] stays distinct from nil.
func cloneProviderConfig(pc ProviderConfig) ProviderConfig {
	pc.ExtraArgs = slices.Clone(pc.ExtraArgs)
	return pc
}

// checkAccountStores applies the filesystem rules to resolved accounts: a
// missing directory is fine, but an existing non-directory and two accounts of
// the same kind aliasing the same directory are errors.
func checkAccountStores(accounts []Account) error {
	type existingStore struct {
		id   string
		info os.FileInfo
	}
	seen := map[string][]existingStore{}
	type existingFile struct {
		id   string
		path string
		info os.FileInfo
	}
	files := map[string][]existingFile{}
	kindFiles := map[string][]string{
		kindClaude: {".credentials.json", "settings.json"},
		kindCodex:  {"auth.json", "hooks.json"},
	}
	for _, a := range accounts {
		if a.CredentialDir == "" {
			continue
		}
		info, err := os.Stat(a.CredentialDir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("%s: credential_dir %s: %w", a.Key, a.CredentialDir, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("%s: credential_dir %s is not a directory", a.Key, a.CredentialDir)
		}
		for _, prev := range seen[a.Key.Kind] {
			if os.SameFile(prev.info, info) {
				return fmt.Errorf("%s: credential_dir %s is the same directory as %s", a.Key, a.CredentialDir, prev.id)
			}
		}
		seen[a.Key.Kind] = append(seen[a.Key.Kind], existingStore{id: a.Key.String(), info: info})

		// Distinct directories can still alias an individual credential or
		// hook file through a symlink. That would make two logins share or
		// overwrite one file, so reject it before either is used.
		for _, name := range kindFiles[a.Key.Kind] {
			path := filepath.Join(a.CredentialDir, name)
			fi, err := os.Stat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return fmt.Errorf("%s: %s: %w", a.Key, path, err)
			}
			key := a.Key.Kind + "\x00" + name
			for _, prev := range files[key] {
				if os.SameFile(prev.info, fi) {
					return fmt.Errorf("%s: %s is the same file as %s's", a.Key, path, prev.id)
				}
			}
			files[key] = append(files[key], existingFile{id: a.Key.String(), path: path, info: fi})
		}
	}
	return nil
}
