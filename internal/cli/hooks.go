package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/wavever/CCLimitPing/internal/activity"
	"github.com/wavever/CCLimitPing/internal/config"
	"github.com/wavever/CCLimitPing/internal/provider"
)

// Hooks let limitping detect whether a Claude/Codex session is actually mid-turn
// (instead of merely having a live process). install/uninstall register or strip
// limitping's hook entries in each CLI's config; the entries invoke the hidden
// `limitping hook <provider>` command (see hook.go).

func newHooksCmd() *cobra.Command {
	text := localizedText()
	cmd := &cobra.Command{
		Use:   "hooks",
		Short: text.hooksShort,
		Long:  text.hooksLong,
	}
	cmd.AddCommand(newHooksInstallCmd(), newHooksUninstallCmd(), newHooksStatusCmd())
	return cmd
}

func newHooksInstallCmd() *cobra.Command {
	text := localizedText()
	var refresh bool
	cmd := &cobra.Command{
		Use:   "install [selector]",
		Short: text.hooksInstallShort,
		Long:  text.hooksInstallLong,
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if refresh {
				if len(args) > 0 {
					return fmt.Errorf("--refresh repairs every configured account and takes no selector")
				}
				return refreshHooks(cmd.OutOrStdout())
			}
			return runHooks(cmd.OutOrStdout(), argOrAll(args), true)
		},
	}
	// --refresh re-registers the hooks of providers that already have them, so
	// an upgrade picks up events and paths a newer release relies on without
	// installing hooks anyone had chosen not to have. `upgrade` runs it.
	cmd.Flags().BoolVar(&refresh, "refresh", false, "")
	_ = cmd.Flags().MarkHidden("refresh")
	return cmd
}

func newHooksStatusCmd() *cobra.Command {
	text := localizedText()
	return &cobra.Command{
		Use:   "status [selector]",
		Short: text.hooksStatusShort,
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runHooksStatus(cmd.Context(), cmd.OutOrStdout(), text, argOrAll(args))
		},
	}
}

func newHooksUninstallCmd() *cobra.Command {
	text := localizedText()
	return &cobra.Command{
		Use:     "uninstall [selector]",
		Aliases: []string{"rm", "remove"},
		Short:   text.hooksUninstallShort,
		Long:    text.hooksUninstallLong,
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runHooks(cmd.OutOrStdout(), argOrAll(args), false)
		},
	}
}

// hookState is how far a provider's installed hooks match what this build
// registers.
type hookState int

const (
	hooksOff      hookState = iota // never installed (or removed): nothing to report
	hooksOK                        // every event registered, pointing at this binary
	hooksOutdated                  // installed, but missing events or pointing elsewhere
	hooksMissing                   // enabled, yet gone from the CLI's config (another tool rewrote it)
	hooksInvalid                   // present but unreadable/not JSON, so state cannot be known
)

// checkHooks compares an account's hook config with what `hooks install`
// would write. It only reads files, so status can afford it on every run.
func checkHooks(account config.Account) (hookState, string) {
	binPath, _ := os.Executable()
	path, spec, err := providerHookSpec(account, binPath)
	if err != nil {
		return hooksOff, ""
	}
	enabled := activity.Enabled(account.Key)
	root, err := loadJSONObject(path)
	if err != nil {
		// Never disguise an unreadable file as "not installed": install must not
		// overwrite it, and the user needs to know something is wrong.
		return hooksInvalid, path
	}
	hooks, _ := root["hooks"].(map[string]any)
	required := map[string]bool{}
	for _, event := range spec.events {
		required[event] = true
	}
	// Scan every event array. A recognized handler on an event this release
	// does not require is still an installed registration: it must count for
	// health/refresh and be repairable, not look like a clean "off" state.
	present := 0
	current := true
	found := map[string]int{}
	for event, v := range hooks {
		arr, _ := v.([]any)
		for _, g := range arr {
			group, _ := g.(map[string]any)
			handlers, _ := group["hooks"].([]any)
			for _, h := range handlers {
				handler, _ := h.(map[string]any)
				if handler == nil || !spec.isOurs(handler) {
					continue
				}
				present++
				if !spec.isCurrent(handler) || group["matcher"] != "*" {
					current = false
				}
				found[event]++
				if !required[event] {
					current = false
				}
			}
		}
	}
	for event := range required {
		if found[event] != 1 {
			current = false
		}
	}
	switch {
	case present == 0 && !enabled:
		return hooksOff, path
	case present == 0:
		return hooksMissing, path
	case present < len(spec.events) || !enabled || !current:
		return hooksOutdated, path
	default:
		return hooksOK, path
	}
}

// hooksAdvice is the one-line nudge status prints for hooks that need fixing,
// or "" when they are fine (or deliberately absent). OpenCode Go has no CLI
// hooks, so it never gets advice.
func hooksAdvice(text cliText, account config.Account) string {
	if account.Key.Kind != "claude" && account.Key.Kind != "codex" {
		return ""
	}
	switch state, path := checkHooks(account); state {
	case hooksMissing:
		return fmt.Sprintf(text.hooksMissingFmt, account.Key.String(), path, account.Key.String())
	case hooksOutdated:
		return fmt.Sprintf(text.hooksOutdatedFmt, account.Key.String(), account.Key.String())
	default:
		return ""
	}
}

func runHooksStatus(ctx context.Context, out io.Writer, text cliText, selector string) error {
	accounts, err := hookAccounts(selector)
	if err != nil {
		return err
	}
	if len(accounts) == 0 {
		fmt.Fprint(out, text.hooksNoAccounts)
	}
	for _, a := range accounts {
		id := a.Key.String()
		state, path := checkHooks(a)
		word := map[hookState]string{
			hooksOff:      text.hooksStateOff,
			hooksOK:       text.hooksStateOK,
			hooksOutdated: text.hooksStateOutdated,
			hooksMissing:  text.hooksStateMissing,
			hooksInvalid:  text.hooksStateInvalid,
		}[state]
		fmt.Fprintf(out, text.hooksStatusLineFmt, id, word, path)
		if advice := hooksAdvice(text, a); advice != "" {
			fmt.Fprint(out, advice)
		}
		if a.Key.Kind == "codex" && state != hooksOff {
			printCodexHookTrust(ctx, out, text, a)
		}
	}
	return nil
}

// printCodexHookTrust reports whether Codex will actually run limitping's hooks:
// installing them is not enough, Codex runs a command hook only once the user
// has trusted it in /hooks, and again after any edit to it.
func printCodexHookTrust(ctx context.Context, out io.Writer, text cliText, account config.Account) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	hooks, err := provider.CodexHooks(ctx, account.CredentialDir)
	if err != nil {
		fmt.Fprintf(out, text.hooksTrustUnknownFmt, err)
		return
	}
	binPath, _ := os.Executable()
	spec := codexSpec(binPath, account)
	var untrusted []string
	ours := 0
	for _, h := range hooks {
		handler := map[string]any{"type": "command", "command": h.Command}
		if !spec.isOurs(handler) {
			continue
		}
		ours++
		if !h.Runs() {
			untrusted = append(untrusted, h.EventName+"="+h.TrustStatus)
		}
	}
	switch {
	case ours == 0:
		return
	case len(untrusted) > 0:
		fmt.Fprintf(out, text.hooksUntrustedFmt, strings.Join(untrusted, ", "))
	default:
		fmt.Fprint(out, text.hooksTrusted)
	}
}

// refreshHooks re-installs the hooks of every configured hook-capable account
// that has them enabled or has any recognized registration, quietly leaving
// never-installed ones alone.
func refreshHooks(out io.Writer) error {
	accounts, err := hookAccounts("all")
	if err != nil {
		return err
	}
	for _, a := range accounts {
		state, _ := checkHooks(a)
		if state == hooksOK {
			continue
		}
		if state == hooksOff && !activity.Enabled(a.Key) {
			continue
		}
		if err := runHooksAccount(out, a, true); err != nil {
			return err
		}
	}
	return nil
}

func runHooks(out io.Writer, selector string, install bool) error {
	accounts, err := hookAccounts(selector)
	if err != nil {
		return err
	}
	for _, a := range accounts {
		if err := runHooksAccount(out, a, install); err != nil {
			return err
		}
	}
	// Only Codex gates command hooks behind a one-time /hooks trust; Claude Code
	// loads them automatically.
	if install {
		for _, a := range accounts {
			if a.Key.Kind == "codex" {
				fmt.Fprint(out, localizedText().hooksTrustCodex)
				break
			}
		}
	}
	return nil
}

func runHooksAccount(out io.Writer, account config.Account, install bool) error {
	text := localizedText()
	id := account.Key.String()
	binPath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locating limitping binary: %w", err)
	}
	path, spec, err := providerHookSpec(account, binPath)
	if err != nil {
		return err
	}
	changed, err := applyHooks(path, spec, install)
	if err != nil {
		return fmt.Errorf("%s hooks: %w", id, err)
	}
	if err := activity.SetEnabled(account.Key, install); err != nil {
		return fmt.Errorf("%s hooks: %w", id, err)
	}
	switch {
	case install:
		fmt.Fprintf(out, text.hooksInstalledFmt, id, path)
	case changed:
		fmt.Fprintf(out, text.hooksRemovedFmt, id, path)
	default:
		fmt.Fprintf(out, text.hooksNothingFmt, id, path)
	}
	return nil
}

// removeHooksBestEffort strips limitping's hook entries from every hook-capable
// account. Used during uninstall so we don't leave hooks pointing at a deleted
// binary; failures are reported but never abort the uninstall.
func removeHooksBestEffort(errOut io.Writer) {
	binPath, _ := os.Executable()
	var accounts []config.Account
	if cfg, err := config.Load(); err != nil {
		fmt.Fprintf(errOut, "warning: loading config: %v\n", err)
		home, _ := os.UserHomeDir()
		accounts = []config.Account{
			{Key: config.AccountKey{Kind: "claude", Name: "default"}, CredentialDir: filepath.Join(home, ".claude"), DefaultStore: true},
			{Key: config.AccountKey{Kind: "codex", Name: "default"}, CredentialDir: filepath.Join(home, ".codex"), DefaultStore: true},
		}
	} else {
		all, err := cfg.Accounts()
		if err != nil {
			fmt.Fprintf(errOut, "warning: loading config: %v\n", err)
		} else {
			for _, a := range all {
				if a.Key.Kind == "claude" || a.Key.Kind == "codex" {
					accounts = append(accounts, a)
				}
			}
		}
	}
	for _, a := range accounts {
		path, spec, err := providerHookSpec(a, binPath)
		if err != nil {
			continue
		}
		if _, err := applyHooks(path, spec, false); err != nil {
			fmt.Fprintf(errOut, "warning: removing %s hooks: %v\n", a.Key, err)
			continue
		}
		_ = activity.SetEnabled(a.Key, false)
	}
}

// hookAccounts maps the CLI selector to hook-capable accounts. "all" (or
// nothing) means every configured Claude and Codex account, disabled ones
// included; an explicit selector resolves through the shared account rules.
func hookAccounts(selector string) ([]config.Account, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	if selector == "" || selector == "all" {
		all, err := cfg.Accounts()
		if err != nil {
			return nil, err
		}
		var out []config.Account
		for _, a := range all {
			if a.Key.Kind == "claude" || a.Key.Kind == "codex" {
				out = append(out, a)
			}
		}
		return out, nil
	}
	return selectAccounts(cfg, selector, "claude", "codex")
}

func argOrAll(args []string) string {
	if len(args) > 0 {
		return args[0]
	}
	return "all"
}

func providerHookSpec(account config.Account, binPath string) (string, hookSpec, error) {
	switch account.Key.Kind {
	case "claude":
		return filepath.Join(account.CredentialDir, "settings.json"), claudeSpec(binPath, account), nil
	case "codex":
		return filepath.Join(account.CredentialDir, "hooks.json"), codexSpec(binPath, account), nil
	}
	return "", hookSpec{}, fmt.Errorf("provider %q has no CLI hooks", account.Key.Kind)
}

// hookSpec describes an account's hook wiring: which events to register, the
// handler to insert, how to recognize our own handlers in that provider's file,
// and how to tell the exact account's handler from an older or wrong-account
// registration.
type hookSpec struct {
	events    []string
	handler   map[string]any
	isOurs    func(handler map[string]any) bool
	isCurrent func(handler map[string]any) bool
}

// claudeSpec wires an account's settings.json. Claude command hooks take a
// command plus an args array, so path quoting is a non-issue. StopFailure
// matters as much as Stop: a turn an API error ends — a usage limit above all —
// fires it instead of Stop.
func claudeSpec(binPath string, account config.Account) hookSpec {
	id := account.Key.String()
	return hookSpec{
		events: []string{"UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop", "StopFailure", "SessionEnd"},
		handler: map[string]any{
			"type":    "command",
			"command": binPath,
			"args":    []any{"hook", id},
		},
		isOurs: func(h map[string]any) bool {
			sel, ok := claudeHandlerSelector(h)
			return ok && selectorForFile("claude", sel)
		},
		isCurrent: func(h map[string]any) bool {
			sel, ok := claudeHandlerSelector(h)
			if !ok || sel != id {
				return false
			}
			command, _ := h["command"].(string)
			return isCurrentLimitpingExecutable(command)
		},
	}
}

// codexSpec wires an account's hooks.json. Codex command hooks take a single
// command string, so the binary path is quoted if it contains spaces. Interrupt
// ends a turn the user cut short, which does not fire Stop.
func codexSpec(binPath string, account config.Account) hookSpec {
	id := account.Key.String()
	return hookSpec{
		events: []string{"UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop", "Interrupt", "SessionEnd"},
		handler: map[string]any{
			"type":    "command",
			"command": quoteCmd(binPath) + " hook " + id,
		},
		isOurs: func(h map[string]any) bool {
			sel, ok := codexHandlerSelector(h)
			return ok && selectorForFile("codex", sel)
		},
		isCurrent: func(h map[string]any) bool {
			sel, ok := codexHandlerSelector(h)
			if !ok || sel != id {
				return false
			}
			exe, _, _ := splitHookCommand(h["command"].(string))
			return isCurrentLimitpingExecutable(exe)
		},
	}
}

// selectorForFile accepts the file's bare kind or a valid full ID of that kind.
func selectorForFile(kind, selector string) bool {
	if selector == kind {
		return true
	}
	key, err := config.ParseAccountKey(selector)
	return err == nil && key.Kind == kind
}

func claudeHandlerSelector(h map[string]any) (string, bool) {
	if h["type"] != "command" {
		return "", false
	}
	command, _ := h["command"].(string)
	if !isLimitpingExecutable(command) {
		return "", false
	}
	arr, ok := h["args"].([]any)
	if !ok || len(arr) != 2 {
		return "", false
	}
	sub, _ := arr[0].(string)
	sel, _ := arr[1].(string)
	if sub != "hook" || sel == "" {
		return "", false
	}
	return sel, true
}

func codexHandlerSelector(h map[string]any) (string, bool) {
	if h["type"] != "command" {
		return "", false
	}
	command, _ := h["command"].(string)
	exe, rest, ok := splitHookCommand(command)
	if !ok || !isLimitpingExecutable(exe) {
		return "", false
	}
	fields := strings.Fields(rest)
	if len(fields) != 2 || fields[0] != "hook" || fields[1] == "" {
		return "", false
	}
	return fields[1], true
}

// splitHookCommand splits a Codex command into its one executable token and the
// exact remainder. A quoted executable may contain spaces; anything after it is
// kept verbatim so operators or suffixes cannot masquerade as our handler.
func splitHookCommand(command string) (exe, rest string, ok bool) {
	if command == "" || strings.ContainsAny(command, "\n\r\t") {
		return "", "", false
	}
	if strings.HasPrefix(command, `"`) {
		end := strings.Index(command[1:], `"`)
		if end < 0 {
			return "", "", false
		}
		exe = command[1 : 1+end]
		tail := command[1+end+1:]
		if !strings.HasPrefix(tail, " ") {
			return "", "", false
		}
		rest = tail[1:]
	} else {
		sep := strings.IndexByte(command, ' ')
		if sep <= 0 {
			return "", "", false
		}
		exe = command[:sep]
		rest = command[sep+1:]
	}
	if exe == "" || strings.ContainsAny(exe, "\"") {
		return "", "", false
	}
	// Codex executes hooks through a shell. Only the exact generated shape is
	// ours; any operator, expansion, redirect or non-single-space whitespace
	// could change what actually runs.
	if strings.ContainsAny(exe, hookShellMeta) || strings.ContainsAny(rest, hookShellMeta) {
		return "", "", false
	}
	if rest == "" || strings.HasPrefix(rest, " ") || strings.HasSuffix(rest, " ") || strings.Contains(rest, "  ") {
		return "", "", false
	}
	return exe, rest, true
}

const hookShellMeta = ";&|$`<>\\*?[]{}()!#~"

// isCurrentLimitpingExecutable reports whether command resolves to this exact
// running binary. Symlinks and aliases count; a moved copy at another path does
// not, even if its basename is still limitping.
func isCurrentLimitpingExecutable(command string) bool {
	computed, ok := resolveExecutable(command)
	if !ok {
		return false
	}
	current, err := os.Executable()
	if err != nil {
		return false
	}
	cur, ok := resolveExecutable(current)
	if !ok {
		return false
	}
	ci, err := os.Stat(cur)
	if err != nil {
		return false
	}
	ii, err := os.Stat(computed)
	if err != nil {
		return false
	}
	return os.SameFile(ci, ii)
}

func resolveExecutable(command string) (string, bool) {
	if command == "" {
		return "", false
	}
	path := command
	if !filepath.IsAbs(path) && !strings.ContainsRune(path, os.PathSeparator) {
		if found, err := exec.LookPath(path); err == nil {
			path = found
		}
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	if _, err := os.Stat(path); err != nil {
		return "", false
	}
	return path, true
}

// isLimitpingExecutable reports whether a hook command could run this product:
// the current binary itself, or one of its installed names.
func isLimitpingExecutable(command string) bool {
	if command == "" {
		return false
	}
	if isCurrentLimitpingExecutable(command) {
		return true
	}
	switch strings.ToLower(filepath.Base(command)) {
	case "limitping", "lmp", "limitping.exe", "lmp.exe":
		return true
	}
	return false
}

// applyHooks merges (install) or strips (uninstall) our hook entries in a JSON
// hooks file, preserving any other settings and making a .bak first. It reports
// whether the file was written.
func applyHooks(path string, spec hookSpec, install bool) (bool, error) {
	if !install {
		if _, err := os.Stat(path); err != nil {
			if os.IsNotExist(err) {
				return false, nil // nothing to remove
			}
			return false, err
		}
	}
	root, err := loadJSONObject(path)
	if err != nil {
		return false, err
	}
	mergeHooks(root, spec, install)
	if err := writeJSONWithBackup(path, root); err != nil {
		return false, err
	}
	return true, nil
}

// mergeHooks ensures each of spec.events holds exactly one of our matcher-groups
// (any prior copy is removed first, for idempotency). When install is false it
// only removes ours and drops the now-empty event arrays.
func mergeHooks(root map[string]any, spec hookSpec, install bool) {
	hooks, _ := root["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	// Clean every event array, not just the ones this release registers.
	// Older releases and wrong-account registrations may sit on other events;
	// leaving them behind makes status forever outdated.
	for event, v := range hooks {
		arr, ok := v.([]any)
		if !ok {
			continue
		}
		arr = removeOurHandlers(arr, spec.isOurs)
		if len(arr) == 0 {
			delete(hooks, event)
		} else {
			hooks[event] = arr
		}
	}
	if install {
		for _, event := range spec.events {
			arr, _ := hooks[event].([]any)
			hooks[event] = append(arr, ourGroup(spec.handler))
		}
	}
	if len(hooks) == 0 {
		delete(root, "hooks")
	} else {
		root["hooks"] = hooks
	}
}

func ourGroup(handler map[string]any) map[string]any {
	return map[string]any{
		"matcher": "*",
		"hooks":   []any{handler},
	}
}

// removeOurHandlers strips every handler isOurs recognizes, leaving foreign
// siblings and the group's matcher metadata intact. A group is dropped only
// when no handlers remain.
func removeOurHandlers(arr []any, isOurs func(map[string]any) bool) []any {
	out := arr[:0:0] // fresh backing array; never aliases the input
	for _, g := range arr {
		group, ok := g.(map[string]any)
		if !ok {
			out = append(out, g)
			continue
		}
		handlers, ok := group["hooks"].([]any)
		if !ok {
			out = append(out, g)
			continue
		}
		kept := handlers[:0:0]
		for _, h := range handlers {
			if handler, ok := h.(map[string]any); ok && isOurs(handler) {
				continue
			}
			kept = append(kept, h)
		}
		if len(kept) == 0 {
			continue
		}
		group["hooks"] = kept
		out = append(out, group)
	}
	return out
}

func groupContainsOurs(group map[string]any, isOurs func(map[string]any) bool) bool {
	handlers, ok := group["hooks"].([]any)
	if !ok {
		return false
	}
	for _, h := range handlers {
		if handler, ok := h.(map[string]any); ok && isOurs(handler) {
			return true
		}
	}
	return false
}

func argsEqual(v any, want ...string) bool {
	arr, ok := v.([]any)
	if !ok || len(arr) != len(want) {
		return false
	}
	for i, w := range want {
		if s, ok := arr[i].(string); !ok || s != w {
			return false
		}
	}
	return true
}

func quoteCmd(path string) string {
	if strings.ContainsAny(path, " \t") {
		return `"` + path + `"`
	}
	return path
}

func loadJSONObject(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]any{}, nil
		}
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, fmt.Errorf("parsing %s: empty file", path)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

func writeJSONWithBackup(path string, obj any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := backupFile(path); err != nil {
		return err
	}
	data, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

func backupFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // nothing to back up
		}
		return err
	}
	return os.WriteFile(path+".bak", data, 0o644)
}
