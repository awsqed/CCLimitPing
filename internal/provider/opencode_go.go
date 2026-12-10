package provider

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/wavever/CCLimitPing/internal/auth"
	"github.com/wavever/CCLimitPing/internal/config"
	"github.com/wavever/CCLimitPing/internal/usage"
)

const (
	// opencodeGoDefaultModel is used when the config names no model. Any paid
	// Go model starts a window; this one has a large monthly allowance and a
	// low price, so a ping costs little and does not eat a scarce model's cap.
	opencodeGoDefaultModel  = "opencode-go/deepseek-v4.1-flash"
	opencodeGoDefaultPrompt = "Do not perform any work. Reply with exactly: OK"
	// opencodeGoPingTitle labels the synthetic session, and keeps the CLI from
	// spending a request generating a title of its own.
	opencodeGoPingTitle = "limitping-ping"
	// opencodeGoCleanupTimeout bounds the cleanup `opencode session delete` after
	// the ping itself has already finished.
	opencodeGoCleanupTimeout = 10 * time.Second
	// opencodeGoAnchorSkew is how much clock disagreement opencodeGoWindow
	// tolerates when deciding whether a rolling window has actually started.
	opencodeGoAnchorSkew = 5 * time.Second
)

// OpenCodeGo reads the Go allowance through OpenCode's own local API and
// triggers windows with a headless `opencode run`. Both paths therefore reuse
// the credentials the opencode CLI already holds, including the OAuth refresh
// it performs, and no separate login or key is needed.
type OpenCodeGo struct {
	account config.Account
}

func NewOpenCodeGo(account config.Account) *OpenCodeGo {
	return &OpenCodeGo{account: account}
}

func (o *OpenCodeGo) Account() config.Account { return o.account }

// OpenCodeGo only runs as a native, default-store singleton in this release.
// An explicit credential directory cannot be isolated from the user's login
// until CLI login isolation is verified, so it is rejected rather than served
// from an ambient login.
func (o *OpenCodeGo) checkNativeRoute() error {
	if !o.account.DefaultStore {
		return fmt.Errorf("%s: explicit OpenCode Go credential directories are disabled until CLI login isolation is verified", o.account.Key)
	}
	return nil
}

// opencodeGoUsageEnvelope is the shape of
// `opencode api experimental.usage.limits`.
type opencodeGoUsageEnvelope struct {
	Data *struct {
		Workspace struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"workspace"`
		Go *struct {
			Rolling opencodeGoMeter `json:"rolling"`
			Weekly  opencodeGoMeter `json:"weekly"`
			Monthly opencodeGoMeter `json:"monthly"`
		} `json:"go"`
	} `json:"data"`
}

// opencodeGoMeter is one of Go's allowance meters. ResetsAt is milliseconds
// since the Unix epoch, and Limited is the backend's own verdict that the
// meter is at its limit.
type opencodeGoMeter struct {
	Percent  float64 `json:"percent"`
	Limited  bool    `json:"limited"`
	ResetsAt int64   `json:"resetsAt"`
}

func (o *OpenCodeGo) ReadUsage(ctx context.Context) (*usage.Usage, error) {
	// Stamp the read before the command runs: while no window is running, the
	// API reports one ending a full 5h from the moment it handles the request.
	// Read after the command, that hypothetical reset is a few seconds short of
	// 5h and looks anchored; read before it, it is at least 5h away.
	if err := o.checkNativeRoute(); err != nil {
		return nil, err
	}
	readAt := time.Now()
	scratch, err := opencodeGoScratchFor(o.account)
	if err != nil {
		return nil, err
	}
	raw, err := opencodeGoUsageJSON(ctx, o.account, scratch)
	if err != nil {
		return nil, err
	}
	return opencodeGoUsageFromJSON(raw, readAt)
}

// opencodeGoUsageJSON runs the local OpenCode API. --standalone keeps the read
// working whether or not the background server happens to be running; the
// server it starts handles Console OAuth refresh and org selection, which a
// direct HTTP call would have to reproduce.
func opencodeGoUsageJSON(ctx context.Context, account config.Account, scratch opencodeGoScratch) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "opencode", "--standalone", "api", "experimental.usage.limits")
	cmd.Dir = scratch.work
	cmd.Env = opencodeGoEnv(os.Environ(), account, scratch)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	// Left nil so the child reads /dev/null rather than an open stdin.
	cmd.Stdin = nil
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("opencode usage read failed: %w: %s", err, opencodeGoTail(stderr.Bytes(), stdout.Bytes()))
	}
	return stdout.Bytes(), nil
}

// opencodeGoUsageFromJSON normalizes the API response into the shared model. A
// nil data is an account that is not signed in; a missing go block is a
// workspace without a Go subscription.
func opencodeGoUsageFromJSON(raw []byte, now time.Time) (*usage.Usage, error) {
	var env opencodeGoUsageEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("opencode usage response: %w", err)
	}
	if env.Data == nil {
		return nil, errors.New("opencode-go: not signed in to OpenCode Console (run `opencode auth login`)")
	}
	if env.Data.Go == nil {
		return nil, fmt.Errorf("opencode-go: workspace %q has no OpenCode Go subscription", env.Data.Workspace.Name)
	}
	g := env.Data.Go
	u := &usage.Usage{
		Provider:  "opencode-go",
		Plan:      "Go",
		FiveHour:  opencodeGoWindow(g.Rolling, 5*time.Hour, now),
		Weekly:    opencodeGoWindow(g.Weekly, 7*24*time.Hour, now),
		Monthly:   opencodeGoWindow(g.Monthly, 0, now),
		FetchedAt: now,
		Raw:       append([]byte(nil), raw...),
	}
	return u, nil
}

func opencodeGoWindow(m opencodeGoMeter, length time.Duration, now time.Time) usage.Window {
	w := usage.Window{
		UsedPercent:   m.Percent,
		WindowSeconds: int(length / time.Second),
	}
	if m.Limited {
		w.UsedPercent = 100
	}
	if m.ResetsAt > 0 {
		w.ResetsAt = time.UnixMilli(m.ResetsAt)
		// A rolling window that ended in the past is not running: the next
		// request starts a new one. Leaving the stale reset on would make
		// watch wait out a window that is already free.
		//
		// A rolling window with its whole length still ahead is not running
		// either. The API never says "no window is running": it answers with a
		// hypothetical one that resets five hours after the read, so its reset
		// time slides forward on every poll. Taking that at face value made
		// watch sit on a window it had never started and never ping. now is
		// stamped before the command runs (see ReadUsage), so an idle window is
		// at least its full length away while an anchored one is strictly
		// closer; the skew only absorbs clock disagreement.
		if length == 5*time.Hour {
			remaining := w.ResetsAt.Sub(now)
			if remaining <= 0 || (w.UsedPercent == 0 && remaining >= length-opencodeGoAnchorSkew) {
				w.ResetsAt = time.Time{}
			}
		}
	}
	return w
}

func (o *OpenCodeGo) Trigger(ctx context.Context, dryRun bool) (*TriggerResult, error) {
	if err := o.checkNativeRoute(); err != nil {
		return nil, err
	}
	prompt := o.account.ProviderConfig.Prompt
	if prompt == "" {
		prompt = opencodeGoDefaultPrompt
	}
	model := o.account.ProviderConfig.Model
	if model == "" {
		model = opencodeGoDefaultModel
	}
	// A session id chosen up front lets the synthetic session be deleted
	// afterwards; `opencode run` cannot skip persisting it. --title keeps the
	// CLI from spending a second request generating one.
	sessionID := opencodeGoSessionID()
	args := []string{
		// --standalone is what makes the isolation below authoritative: a
		// long-running background server would have been started with the
		// user's own global config, and would ignore this ping's.
		"--standalone", "run", "--format", "json",
		"--model", model,
		"--session", sessionID,
		"--title", opencodeGoPingTitle,
	}
	args = append(args, o.account.ProviderConfig.ExtraArgs...)
	args = append(args, prompt)
	res := &TriggerResult{
		Command: "opencode " + shellJoin(args),
		Model:   model,
	}
	if _, err := opencodeGoScratchLocation(o.account); err != nil {
		return res, err
	}
	if dryRun {
		return res, nil
	}

	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "opencode", args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.Stdin = nil
	// Run the ping in a private, empty project with no global instructions and
	// every tool denied. Without that isolation the model reads whatever
	// AGENTS.md the working directory carries, decides to do work, and turns a
	// one-request ping into a long tool loop — the very cost the ping exists to
	// avoid.
	scratch, err := opencodeGoScratchFor(o.account)
	if err != nil {
		return res, err
	}
	cmd.Dir = scratch.work
	cmd.Env = opencodeGoEnv(os.Environ(), o.account, scratch)
	err = cmd.Run()
	opencodeGoDeleteSession(sessionID, scratch.work, cmd.Env)
	if err != nil {
		return res, fmt.Errorf("opencode run failed: %w: %s", err, opencodeGoTail(stderr.Bytes(), stdout.Bytes()))
	}
	if !opencodeGoRunUsage(stdout.Bytes(), res) {
		// A clean exit with no finished step means nothing reached the model,
		// so no window was started.
		return res, fmt.Errorf("opencode run finished no step, so no window was started: %s",
			opencodeGoTail(stderr.Bytes(), stdout.Bytes()))
	}
	return res, nil
}

// opencodeGoEvent is the part of one `opencode run --format json` line this
// package reads. The final step_finish carries the turn's tokens and cost.
type opencodeGoEvent struct {
	Type string `json:"type"`
	Part struct {
		Type   string  `json:"type"`
		Cost   float64 `json:"cost"`
		Tokens struct {
			Input     int `json:"input"`
			Output    int `json:"output"`
			Reasoning int `json:"reasoning"`
			Cache     struct {
				Read  int `json:"read"`
				Write int `json:"write"`
			} `json:"cache"`
		} `json:"tokens"`
	} `json:"part"`
}

// opencodeGoRunUsage reads the tokens and cost out of the JSONL events and
// reports whether a finished step was seen at all.
func opencodeGoRunUsage(out []byte, res *TriggerResult) bool {
	var input, output int
	finished := false
	for _, line := range bytes.Split(out, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var ev opencodeGoEvent
		if json.Unmarshal(line, &ev) != nil || ev.Type != "step_finish" {
			continue
		}
		finished = true
		t := ev.Part.Tokens
		// input excludes cache reads and writes; output excludes reasoning.
		// Fold both back in so "in / out" matches what the request processed.
		input += t.Input + t.Cache.Read + t.Cache.Write
		output += t.Output + t.Reasoning
		res.CostUSD += ev.Part.Cost
	}
	if !finished {
		return false
	}
	res.HasUsage = true
	res.InputTokens = input
	res.OutputTokens = output
	res.TotalTokens = input + output
	return true
}

func opencodeGoSessionID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("ses_lp%d", time.Now().UnixNano())
	}
	return "ses_lp" + hex.EncodeToString(b[:])
}

// opencodeGoConfig is the entire config of limitping's private OpenCode
// instance: deny every tool. OpenCode commands only have to be billable
// requests, and a tool call would turn one into a longer, more expensive turn.
const opencodeGoConfig = `{
  "$schema": "https://opencode.ai/config.json",
  "permissions": [
    { "action": "*", "resource": "*", "effect": "deny" }
  ]
}
`

// opencodeGoScratch is one account's private OpenCode scratch space.
type opencodeGoScratch struct {
	work   string
	config string
	state  string
	cache  string
}

// opencodeGoScratchFor prepares (or reuses) the account's private project,
// config, state and cache directories under <user cache>/limitping/opencode-go/
// acct-<name>, and writes the restrictive config. A missing user cache
// directory is reported against the account; there is no temporary fallback.
func opencodeGoScratchFor(account config.Account) (opencodeGoScratch, error) {
	s, err := opencodeGoScratchLocation(account)
	if err != nil {
		return opencodeGoScratch{}, err
	}
	for _, dir := range []string{s.work, s.config, s.state, s.cache} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return opencodeGoScratch{}, fmt.Errorf("%s: creating OpenCode scratch space: %w", account.Key, err)
		}
	}
	if err := os.WriteFile(filepath.Join(s.config, "opencode.json"), []byte(opencodeGoConfig), 0o600); err != nil {
		return opencodeGoScratch{}, fmt.Errorf("%s: writing OpenCode scratch config: %w", account.Key, err)
	}
	return s, nil
}

// opencodeGoScratchLocation resolves the scratch paths without creating
// anything. Dry runs still need to know that the account has a usable cache
// location, even though they must not leave directories behind.
func opencodeGoScratchLocation(account config.Account) (opencodeGoScratch, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return opencodeGoScratch{}, fmt.Errorf("%s: locating the user cache directory for OpenCode's private scratch space: %w", account.Key, err)
	}
	root := filepath.Join(base, "limitping", "opencode-go", "acct-"+account.Key.Name)
	return opencodeGoScratch{
		work:   filepath.Join(root, "work"),
		config: filepath.Join(root, "config"),
		state:  filepath.Join(root, "state"),
		cache:  filepath.Join(root, "cache"),
	}, nil
}

// opencodeGoEnv builds a fresh environment for one OpenCode account: the
// private config and work directories always, plus the data directory for an
// explicit account. The default singleton keeps the ambient XDG data, state and
// cache directories, exactly as the user's own OpenCode would.
func opencodeGoEnv(base []string, account config.Account, s opencodeGoScratch) []string {
	set := map[string]string{
		"OPENCODE_CONFIG_DIR": s.config,
	}
	if !account.DefaultStore {
		set["XDG_DATA_HOME"] = account.CredentialDir
		set["XDG_STATE_HOME"] = s.state
		set["XDG_CACHE_HOME"] = s.cache
	}
	return auth.OverrideEnv(base, set, "OPENCODE_CONFIG", "OPENCODE_CONFIG_CONTENT", "OPENCODE_CONFIG_PROJECT_DISABLE")
}

// opencodeGoDeleteSession removes the ping's synthetic session, best effort:
// the ping already succeeded, and a leftover session is not worth reporting as
// a failed ping.
func opencodeGoDeleteSession(id, dir string, env []string) {
	ctx, cancel := context.WithTimeout(context.Background(), opencodeGoCleanupTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "opencode", "session", "delete", id)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin = nil
	_ = cmd.Run()
}

func opencodeGoTail(stdout, stderr []byte) string {
	tail := strings.TrimSpace(string(stderr))
	if tail == "" {
		tail = strings.TrimSpace(string(stdout))
	}
	const max = 500
	if len(tail) > max {
		tail = "..." + tail[len(tail)-max:]
	}
	return tail
}
