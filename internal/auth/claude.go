// Package auth loads (and, when necessary, refreshes) the OAuth credentials
// that Claude Code and Codex already store on disk / in the Keychain. We reuse
// the official tools' credentials rather than managing our own login.
package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"sync"
	"time"
)

// claudeOAuthClientID is Claude Code's public OAuth client id, used for the
// refresh-token grant. Refresh rotates the token in the same store the official
// CLI reads, keeping both in sync. If Anthropic changes this, update here.
const claudeOAuthClientID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"

const (
	claudeKeychainServiceBase = "Claude Code-credentials"
	// Claude Code refreshes against platform.claude.com since 2.1.2xx; the old
	// console.anthropic.com address still answers, but only for now.
	claudeTokenEndpoint = "https://platform.claude.com/v1/oauth/token"
)

// ClaudeLocation is one Claude Code login's credential location. Dir is the
// resolved config directory (~/.claude for the native store, the configured
// credential_dir otherwise). DefaultStore marks the native store, whose
// Keychain item and global config file have no per-directory suffix.
type ClaudeLocation struct {
	Dir          string
	DefaultStore bool
}

// CredentialsPath is the plaintext credential file Claude Code falls back to
// off macOS (and on macOS when the Keychain is unavailable).
func (l ClaudeLocation) CredentialsPath() string {
	return filepath.Join(l.Dir, ".credentials.json")
}

// GlobalConfigPath is Claude Code's global .claude.json. The native store keeps
// it beside ~/.claude in the home directory; a configured directory keeps it
// inside that directory.
func (l ClaudeLocation) GlobalConfigPath() string {
	if l.DefaultStore {
		return filepath.Join(filepath.Dir(l.Dir), ".claude.json")
	}
	return filepath.Join(l.Dir, ".claude.json")
}

// claudeKeychainService names the Keychain item the way Claude Code does: a
// non-default config dir gets its own item, suffixed with a hash of the dir, so
// several Claude Code installs never share one login.
func claudeKeychainService(loc ClaudeLocation) string {
	if loc.DefaultStore {
		return claudeKeychainServiceBase
	}
	sum := sha256.Sum256([]byte(loc.Dir))
	return claudeKeychainServiceBase + "-" + hex.EncodeToString(sum[:])[:8]
}

// ClaudeEnv adjusts a child environment for one Claude Code login. The native
// store uses no credential environment variables at all; an explicit store
// points CLAUDE_CONFIG_DIR at it and never lets a secure-storage override
// redirect the credentials elsewhere.
func ClaudeEnv(base []string, loc ClaudeLocation) []string {
	if loc.DefaultStore {
		return OverrideEnv(base, nil, "CLAUDE_CONFIG_DIR", "CLAUDE_SECURESTORAGE_CONFIG_DIR")
	}
	return OverrideEnv(base, map[string]string{"CLAUDE_CONFIG_DIR": loc.Dir}, "CLAUDE_SECURESTORAGE_CONFIG_DIR")
}

// authHTTPClient performs the OAuth refresh requests; swapped in tests (the
// same seam the provider package uses for its usage client).
var authHTTPClient = http.DefaultClient

// claudeKeychainEnabled gates the macOS Keychain path. Tests disable it so
// they never read from — or write fake credentials into — the real Keychain.
var claudeKeychainEnabled = runtime.GOOS == "darwin"

// claudeSource records where the last successful credential load came from, so
// a refresh writes back to exactly that store and nowhere else.
type claudeSource struct {
	keychain bool
	path     string // plaintext source
	service  string // keychain source
	account  string // keychain item account
}

// ClaudeAuth provides a current Claude access token, reloading from the
// account's store (Keychain on macOS, its .credentials.json elsewhere) and
// refreshing via the refresh token when needed.
type ClaudeAuth struct {
	loc     ClaudeLocation
	mu      sync.Mutex
	access  string
	refresh string
	wrapper map[string]any // full "claudeAiOauth" object, preserved on write-back
	source  claudeSource
}

// NewClaudeAuth returns an empty holder for one location; the token is loaded
// lazily.
func NewClaudeAuth(loc ClaudeLocation) *ClaudeAuth { return &ClaudeAuth{loc: loc} }

// GlobalConfigPath is Claude Code's global .claude.json for this location.
func (a *ClaudeAuth) GlobalConfigPath() string { return a.loc.GlobalConfigPath() }

// Env adjusts a child environment for this location.
func (a *ClaudeAuth) Env(base []string) []string { return ClaudeEnv(base, a.loc) }

// Token returns a cached access token, loading from the store on first use.
func (a *ClaudeAuth) Token(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.access != "" {
		return a.access, nil
	}
	if err := a.loadLocked(); err != nil {
		return "", err
	}
	return a.access, nil
}

// Reload forces a re-read from the store (e.g. the official CLI may have
// refreshed the token since we last read it) and returns the fresh token.
func (a *ClaudeAuth) Reload(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.loadLocked(); err != nil {
		return "", err
	}
	return a.access, nil
}

// Refresh exchanges the refresh token for a new access token and writes the
// rotated credentials back to the store they came from.
func (a *ClaudeAuth) Refresh(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.refresh == "" {
		if err := a.loadLocked(); err != nil {
			return "", err
		}
	}
	if a.refresh == "" {
		return "", fmt.Errorf("claude: no refresh token available")
	}
	// A Keychain item whose account field could not be read cannot be updated
	// without guessing at which item to change, so fail before rotating the
	// token rather than leaving the CLI with a stale one.
	if a.source.keychain && a.source.account == "" {
		return "", errors.New("claude token refresh: the Keychain item account could not be determined; not rotating the token")
	}

	body, _ := json.Marshal(map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": a.refresh,
		"client_id":     claudeOAuthClientID,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, claudeTokenEndpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := authHTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("claude token refresh: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("claude token refresh: HTTP %d", resp.StatusCode)
	}
	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		return "", err
	}
	if tok.AccessToken == "" {
		return "", fmt.Errorf("claude token refresh: empty access_token")
	}
	a.access = tok.AccessToken
	if tok.RefreshToken != "" {
		a.refresh = tok.RefreshToken
	}
	if err := a.persistLocked(tok.ExpiresIn); err != nil {
		// The rotated token stays in memory for this process; the caller sees
		// a sanitized persistence error and no token material.
		return a.access, fmt.Errorf("claude token refresh: saving the rotated credentials: %w", err)
	}
	return a.access, nil
}

func (a *ClaudeAuth) loadLocked() error {
	raw, source, err := readClaudeBlob(a.loc)
	if err != nil {
		return err
	}
	var outer map[string]any
	if err := json.Unmarshal(raw, &outer); err != nil {
		return fmt.Errorf("claude credentials: invalid JSON: %w", err)
	}
	// Credentials are stored either as {"claudeAiOauth": {...}} or flat.
	wrapper := outer
	if inner, ok := outer["claudeAiOauth"].(map[string]any); ok {
		wrapper = inner
	}
	access, _ := wrapper["accessToken"].(string)
	refresh, _ := wrapper["refreshToken"].(string)
	if access == "" {
		return fmt.Errorf("claude credentials: no accessToken found")
	}
	// Commit the source together with the values parsed from it. A malformed
	// reload must leave the previous store's token and write destination
	// untouched, or a 401 retry could rotate the old token into a new item.
	a.source = source
	a.wrapper = wrapper
	a.access = access
	a.refresh = refresh
	return nil
}

// persistLocked writes the updated tokens back to the exact store the last
// load came from, preserving other fields.
func (a *ClaudeAuth) persistLocked(expiresIn int64) error {
	if a.wrapper == nil {
		a.wrapper = map[string]any{}
	}
	a.wrapper["accessToken"] = a.access
	a.wrapper["refreshToken"] = a.refresh
	if expiresIn > 0 {
		a.wrapper["expiresAt"] = time.Now().Add(time.Duration(expiresIn) * time.Second).UnixMilli()
	}
	out := map[string]any{"claudeAiOauth": a.wrapper}
	blob, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return writeClaudeBlob(blob, a.source)
}

// readClaudeBlob returns the raw credentials JSON and where they came from.
func readClaudeBlob(loc ClaudeLocation) (raw []byte, source claudeSource, err error) {
	service := claudeKeychainService(loc)
	if claudeKeychainEnabled {
		blob, account, ok := claudeKeychainRead(service)
		if ok {
			return blob, claudeSource{
				keychain: true,
				service:  service,
				account:  account,
			}, nil
		}
		// fall through to the plaintext fallback
	}
	path := loc.CredentialsPath()
	b, ferr := os.ReadFile(path)
	if ferr != nil {
		if claudeKeychainEnabled {
			return nil, claudeSource{}, fmt.Errorf("claude credentials not found in Keychain (%q) or %s", service, path)
		}
		return nil, claudeSource{}, fmt.Errorf("claude credentials not found at %s: %w", path, ferr)
	}
	return b, claudeSource{path: path}, nil
}

var (
	acctRe     = regexp.MustCompile(`"acct"<blob>="([^"]*)"`)
	passwordRe = regexp.MustCompile(`(?m)^password: (".*")$`)
)

// claudeKeychainRead is one `security` lookup for both the secret and the item
// account. Reading them separately could pair the secret of one duplicate
// service item with the account of another, making write-back update the wrong
// login.
var claudeKeychainRead = readClaudeKeychain

func readClaudeKeychain(service string) ([]byte, string, bool) {
	cmd := exec.Command("security", "find-generic-password", "-s", service, "-g")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, "", false
	}
	m := passwordRe.FindStringSubmatch(stderr.String())
	if m == nil {
		return nil, "", false
	}
	password, err := strconv.Unquote(m[1])
	if err != nil || password == "" {
		return nil, "", false
	}
	account := ""
	if a := acctRe.FindSubmatch(stdout.Bytes()); a != nil {
		account = string(a[1])
	}
	return []byte(password), account, true
}

func writeClaudeBlob(blob []byte, source claudeSource) error {
	if source.keychain {
		args := []string{"add-generic-password", "-U", "-s", source.service, "-w", string(blob)}
		if source.account != "" {
			args = append(args, "-a", source.account)
		}
		return exec.Command("security", args...).Run()
	}
	if source.path == "" {
		return errors.New("no credential store was loaded")
	}
	return os.WriteFile(source.path, blob, 0o600)
}
