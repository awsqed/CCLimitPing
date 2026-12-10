package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/wavever/CCLimitPing/internal/config"
	"github.com/wavever/CCLimitPing/internal/scheduler"
	"github.com/wavever/CCLimitPing/internal/spend"
)

const (
	// bgUsageTimeout bounds each per-provider usage read in `bg status`.
	bgUsageTimeout = 30 * time.Second
	// bgPingHistoryLimit keeps `bg status` readable even after a long-running
	// watcher has accumulated many window starts.
	bgPingHistoryLimit = 10
	// bgLogFollow polls sparingly while idle so `bg logs --follow` can be left
	// open without a steady 2Hz wakeup when the daemon is sleeping for hours.
	bgLogFollowInitialPoll = 500 * time.Millisecond
	bgLogFollowMaxPoll     = 2 * time.Second

	// bgStartTimeout bounds the parent's wait for the detached watcher to
	// publish readiness, and the child's wait for the commit byte.
	bgStartTimeout = 5 * time.Second
	// bgCommitCutoff is strictly shorter than bgStartTimeout. The parent must
	// finish persisting bg.json and commit within this window after it first
	// observes readiness, leaving the child time to act before its own 5s
	// commit wait expires.
	bgCommitCutoff = 4 * time.Second
	// bgTestMetadataDelayEnv delays the parent's bg.json write in tests, so the
	// commit cutoff can be exercised deterministically.
	bgTestMetadataDelayEnv = "LIMITPING_TEST_BG_METADATA_DELAY"
	// bgStopTimeout bounds how long stop waits for a watcher to exit.
	bgStopTimeout       = 5 * time.Second
	bgStopPollInterval  = 100 * time.Millisecond
	bgCommitByte        = 0x01
	bgStartDirName      = "bg-start"
	bgReadyName         = "ready.json"
	bgStartDirFlagName  = "bg-start-dir"
	bgReadyPollInterval = 20 * time.Millisecond
)

// The background command runs `watch` as a detached process so a 5h window chain
// keeps going after the terminal closes. State lives next to the config:
//
//	<config dir>/bg.json   the running watcher's pid + metadata
//	<config dir>/bg.log    the watcher's combined stdout/stderr
//
// One background watcher runs at a time; `start` refuses to launch a second.
// Triggering still works detached because each provider allocates its own PTY;
// neither needs the parent's terminal.

const (
	bgStateName = "bg.json"
	bgLogName   = "bg.log"
)

// bgState is the persisted record of the background watcher.
type bgState struct {
	PID       int       `json:"pid"`
	Provider  string    `json:"provider"` // all|claude|codex|opencode-go|kind:name
	DryRun    bool      `json:"dry_run"`
	StartedAt time.Time `json:"started_at"`
	LogPath   string    `json:"log_path"`
	// Accounts is the ordered full-ID snapshot of the selection at start.
	// Legacy state written before multi-account support has none.
	Accounts []string `json:"accounts,omitempty"`
	// AccountStores is the credential-store snapshot used to detect a config
	// change that makes the running watcher's view stale.
	AccountStores []bgAccountStore `json:"account_stores,omitempty"`
}

// bgAccountStore is one account's identity and credential store as seen when
// the background watcher started.
type bgAccountStore struct {
	ID            string `json:"id"`
	CredentialDir string `json:"credential_dir"`
	DefaultStore  bool   `json:"default_store"`
}

// bgReady is the detached watcher's startup reply. Exactly one of Error or the
// PID/account snapshot is published.
type bgReady struct {
	PID      int              `json:"pid"`
	Accounts []bgAccountStore `json:"accounts,omitempty"`
	Error    string           `json:"error,omitempty"`
}

type bgWatcherState int

const (
	bgWatcherAlive bgWatcherState = iota
	bgWatcherStale
	bgWatcherHeldElsewhere
)

// bgWatcherStatus is the identity-checked view of a persisted bgState. For
// new-format state the account watch locks prove identity; ownerPID is the
// process holding a mismatched lock when it could be read.
type bgWatcherStatus struct {
	state      bgWatcherState
	ownerPID   int
	ownerKnown bool
}

// inspectBgWatcher decides whether the recorded watcher is alive. New-format
// records (with Accounts) are alive only when an account watch lock is held and
// its metadata names the recorded PID: a bare PID is not proof, and an exited
// but unreaped process can keep a PID technically "alive". Legacy records
// without Accounts keep the old PID check.
func inspectBgWatcher(st bgState) (bgWatcherStatus, error) {
	if len(st.Accounts) == 0 {
		if processAlive(st.PID) {
			return bgWatcherStatus{state: bgWatcherAlive}, nil
		}
		return bgWatcherStatus{state: bgWatcherStale}, nil
	}

	var heldElsewhere bgWatcherStatus
	for _, id := range st.Accounts {
		key, err := config.ParseAccountKey(id)
		if err != nil {
			continue
		}
		probe, err := probeWatchLock(key)
		if err != nil {
			return bgWatcherStatus{}, err
		}
		if !probe.held {
			continue
		}
		if probe.ownerOK && probe.owner.PID == st.PID {
			return bgWatcherStatus{state: bgWatcherAlive}, nil
		}
		if heldElsewhere.state != bgWatcherHeldElsewhere {
			heldElsewhere = bgWatcherStatus{
				state:      bgWatcherHeldElsewhere,
				ownerPID:   probe.owner.PID,
				ownerKnown: probe.ownerOK,
			}
		}
	}
	if heldElsewhere.state == bgWatcherHeldElsewhere {
		return heldElsewhere, nil
	}
	return bgWatcherStatus{state: bgWatcherStale}, nil
}

func bgHeldElsewhereError(st bgState, status bgWatcherStatus) error {
	text := localizedText()
	if status.ownerKnown {
		return fmt.Errorf(text.bgLockedElsewhereFmt, st.PID, status.ownerPID)
	}
	return fmt.Errorf(text.bgLockedElsewhereUnknownFmt, st.PID)
}

type bgPingStatus string

const (
	bgPingSucceeded bgPingStatus = "succeeded"
	bgPingFailed    bgPingStatus = "failed"
	bgPingDryRun    bgPingStatus = "dry-run"
)

type bgPingAttempt struct {
	At       time.Time
	Provider string
	Status   bgPingStatus
}

type bgPingHistory struct {
	Attempts  []bgPingAttempt
	Succeeded int
	Failed    int
	DryRun    int
}

func (h bgPingHistory) total() int {
	return h.Succeeded + h.Failed + h.DryRun
}

func newBackgroundCmd() *cobra.Command {
	text := localizedText()
	cmd := &cobra.Command{
		Use:     "background",
		Aliases: []string{"bg"},
		Short:   text.bgShort,
		Long:    text.bgLong,
		Example: text.bgExample,
		Args:    cobra.NoArgs,
		// Bare `limitping bg` reports status — the common "is it running?" check.
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runBgStatus(cmd.Context(), cmd.OutOrStdout())
		},
	}
	cmd.AddCommand(newBgStartCmd(), newBgStatusCmd(), newBgStopCmd(), newBgLogsCmd())
	return cmd
}

func newBgStartCmd() *cobra.Command {
	var dryRun bool
	text := localizedText()
	cmd := &cobra.Command{
		Use:   "start [selector]",
		Short: text.bgStartShort,
		Long:  text.bgStartLong,
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, err := selectorFrom(cmd, args)
			if err != nil {
				return err
			}
			return runBgStart(cmd.Context(), cmd.OutOrStdout(), name, dryRun)
		},
	}
	cmd.Flags().String(providerFlagName, "", text.providerFlag)
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, text.watchDryRunFlag)
	return cmd
}

func newBgStatusCmd() *cobra.Command {
	text := localizedText()
	return &cobra.Command{
		Use:   "status",
		Short: text.bgStatusShort,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runBgStatus(cmd.Context(), cmd.OutOrStdout())
		},
	}
}

func newBgStopCmd() *cobra.Command {
	text := localizedText()
	return &cobra.Command{
		Use:   "stop",
		Short: text.bgStopShort,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runBgStop(cmd.OutOrStdout())
		},
	}
}

func newBgLogsCmd() *cobra.Command {
	var follow bool
	var lines int
	text := localizedText()
	cmd := &cobra.Command{
		Use:   "logs",
		Short: text.bgLogsShort,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runBgLogs(cmd.OutOrStdout(), lines, follow)
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, text.bgLogsFollowFlag)
	cmd.Flags().IntVarP(&lines, "lines", "n", 50, text.bgLogsLinesFlag)
	return cmd
}

// runBgStart launches `limitping watch` detached from the terminal.
func runBgStart(ctx context.Context, out io.Writer, provider string, dryRun bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Validate the provider selection up front so a misconfiguration fails here,
	// visibly, rather than silently in the detached log.
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	targets, err := selectTargets(cfg, provider)
	if err != nil {
		return err
	}
	stores := accountStoresForTargets(targets)
	ids := accountIDs(stores)

	releaseLock, err := acquireBgLifecycleLock()
	if err != nil {
		return err
	}
	defer releaseLock()

	if st, ok := readBgState(); ok {
		status, err := inspectBgWatcher(st)
		if err != nil {
			return err
		}
		switch status.state {
		case bgWatcherAlive:
			return fmt.Errorf("background watch already running (pid %d); stop it first with `%s bg stop`", st.PID, invokedName())
		case bgWatcherHeldElsewhere:
			return bgHeldElsewhereError(st, status)
		default:
			// Stale metadata is cleared only here and in `bg stop`, under bg.lock.
			_ = removeBgState()
		}
	}

	dir, err := config.Dir()
	if err != nil {
		return err
	}
	// The config dir lives under the user profile. On Windows it inherits that
	// profile's ACL, and 0700 is a no-op there; we intentionally rely on the
	// profile ACL rather than adding custom ACL code.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	logPath := filepath.Join(dir, bgLogName)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("opening log %s: %w", logPath, err)
	}
	defer logFile.Close()

	startRoot := filepath.Join(dir, bgStartDirName)
	if err := os.MkdirAll(startRoot, 0o700); err != nil {
		return fmt.Errorf("creating background start directory: %w", err)
	}
	_ = os.Chmod(startRoot, 0o700)
	txnDir, err := os.MkdirTemp(startRoot, "txn-")
	if err != nil {
		return fmt.Errorf("creating background start transaction: %w", err)
	}
	defer os.RemoveAll(txnDir)

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locating limitping binary: %w", err)
	}
	childArgs := []string{"watch"}
	if provider != "" && provider != "all" {
		childArgs = append(childArgs, provider)
	}
	if dryRun {
		childArgs = append(childArgs, "--dry-run")
	}
	childArgs = append(childArgs, "--"+bgStartDirFlagName, txnDir)

	commitR, commitW, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("creating background start pipe: %w", err)
	}

	child := exec.Command(exe, childArgs...)
	child.Stdin = commitR // the commit byte arrives on stdin
	child.Stdout = logFile
	child.Stderr = logFile
	child.SysProcAttr = detachSysProcAttr()
	if err := child.Start(); err != nil {
		_ = commitR.Close()
		_ = commitW.Close()
		return fmt.Errorf("starting background watch: %w", err)
	}
	_ = commitR.Close() // the child owns the read end now
	pid := child.Process.Pid

	abort := func(cause error) error {
		_ = commitW.Close()
		terminateAndReap(child)
		_ = os.RemoveAll(txnDir)
		return cause
	}

	ready, err := waitForBgReady(ctx, txnDir, pid, stores)
	if err != nil {
		return abort(fmt.Errorf("background watch failed to start: %w", err))
	}
	_ = ready
	readySeen := time.Now()

	if err := bgTestMetadataDelay(ctx); err != nil {
		return abort(err)
	}
	st := bgState{
		PID:           pid,
		Provider:      provider,
		DryRun:        dryRun,
		StartedAt:     time.Now(),
		LogPath:       logPath,
		Accounts:      ids,
		AccountStores: stores,
	}
	if err := writeBgState(st); err != nil {
		return abort(fmt.Errorf("recording background state: %w", err))
	}
	// Persisting state can take longer than expected; re-check the cutoff before
	// committing, and treat a miss exactly like any other pre-commit failure.
	if time.Since(readySeen) > bgCommitCutoff {
		_ = removeBgState()
		return abort(fmt.Errorf("background watch start missed the %s commit cutoff; aborting", bgCommitCutoff))
	}
	if err := ctx.Err(); err != nil {
		_ = removeBgState()
		return abort(err)
	}
	if _, err := commitW.Write([]byte{bgCommitByte}); err != nil {
		_ = removeBgState()
		return abort(fmt.Errorf("committing background watch start: %w", err))
	}
	_ = commitW.Close()
	_ = child.Process.Release() // detached: survive this parent
	// The watcher has everything it needs now; no later validation may reject.
	_ = os.RemoveAll(txnDir)

	text := localizedText()
	fmt.Fprintf(out, text.bgStartedFmt, st.PID, strings.Join(ids, ", "), dryRunNote(dryRun))
	fmt.Fprintf(out, text.bgLogPathFmt, logPath)
	fmt.Fprintln(out, text.bgStartFollowUp)
	return nil
}

// accountStoresForTargets snapshots a resolved selection in order.
func accountStoresForTargets(targets []scheduler.Target) []bgAccountStore {
	stores := make([]bgAccountStore, 0, len(targets))
	for _, t := range targets {
		a := t.Provider.Account()
		stores = append(stores, bgAccountStore{
			ID:            a.Key.String(),
			CredentialDir: a.CredentialDir,
			DefaultStore:  a.DefaultStore,
		})
	}
	return stores
}

func accountIDs(stores []bgAccountStore) []string {
	ids := make([]string, len(stores))
	for i, s := range stores {
		ids[i] = s.ID
	}
	return ids
}

// publishBgReady atomically writes the child's startup reply. The parent polls
// for this file and treats its presence as the child having acquired locks.
func publishBgReady(dir string, ready bgReady) error {
	return writeJSONAtomic(filepath.Join(dir, bgReadyName), ready, 0o600)
}

func publishBgReadyError(dir string, cause error) error {
	return publishBgReady(dir, bgReady{Error: cause.Error()})
}

func readBgReady(dir string) (bgReady, bool) {
	data, err := os.ReadFile(filepath.Join(dir, bgReadyName))
	if err != nil {
		return bgReady{}, false
	}
	var ready bgReady
	if err := json.Unmarshal(data, &ready); err != nil {
		return bgReady{}, false
	}
	return ready, true
}

// waitForBgReady waits up to bgStartTimeout for the child to publish a matching
// account snapshot. It never accepts a different selection than the one the
// parent resolved.
func waitForBgReady(ctx context.Context, dir string, pid int, want []bgAccountStore) (bgReady, error) {
	deadline := time.Now().Add(bgStartTimeout)
	for {
		if err := ctx.Err(); err != nil {
			return bgReady{}, err
		}
		if ready, ok := readBgReady(dir); ok {
			if ready.Error != "" {
				return ready, errors.New(ready.Error)
			}
			if ready.PID != pid {
				return ready, fmt.Errorf("startup reply names pid %d, want %d", ready.PID, pid)
			}
			if !sameAccountStores(ready.Accounts, want) {
				return ready, errors.New("startup reply account selection changed")
			}
			return ready, nil
		}
		if !time.Now().Before(deadline) {
			return bgReady{}, fmt.Errorf("timed out after %s", bgStartTimeout)
		}
		time.Sleep(bgReadyPollInterval)
	}
}

// bgTestMetadataDelay is a test seam for the commit cutoff: a positive duration
// in LIMITPING_TEST_BG_METADATA_DELAY suspends the parent just before writing
// bg.json. It is a no-op otherwise.
func bgTestMetadataDelay(ctx context.Context) error {
	raw := os.Getenv(bgTestMetadataDelayEnv)
	if raw == "" {
		return nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func sameAccountStores(a, b []bgAccountStore) bool {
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

// awaitBgCommit blocks the detached watcher until the parent commits the start
// with exactly one 0x01 byte. EOF, a different byte, timeout, cancellation, or
// an unreadable stdin all mean the start was aborted.
func awaitBgCommit(ctx context.Context, r io.Reader) error {
	timeoutErr := fmt.Errorf("timed out after %s waiting for background start commit", bgStartTimeout)
	type result struct {
		b   byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		var b [1]byte
		_, err := io.ReadFull(r, b[:])
		ch <- result{b: b[0], err: err}
	}()
	timer := time.NewTimer(bgStartTimeout)
	defer timer.Stop()
	select {
	case res := <-ch:
		if res.err != nil {
			return fmt.Errorf("background start was not committed: %w", res.err)
		}
		if res.b != bgCommitByte {
			return fmt.Errorf("background start was not committed: unexpected byte %#x", res.b)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return timeoutErr
	}
}

// terminateAndReap stops the not-yet-committed child and waits for it, killing
// it only if the graceful stop does not land quickly.
func terminateAndReap(cmd *exec.Cmd) {
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
}

// runBgStatus reports whether the background watcher is running. When it is, it
// resolves the recorded account snapshot (or, for legacy state, the selector)
// and prints each unchanged account's current usage, ending with a hint at the
// relevant subcommands so they stay discoverable from bare `bg`.
func runBgStatus(ctx context.Context, out io.Writer) error {
	text := localizedText()
	st, ok := readBgState()
	if !ok {
		fmt.Fprintln(out, text.bgNotRunning)
		fmt.Fprintln(out, text.bgHintStart)
		return nil
	}
	// Read-only: a dead pid is reported, never removed. Only start/stop clear
	// stale state, under bg.lock. For new-format state, liveness is proved by
	// the account watch locks, not by the bare pid.
	watcher, err := inspectBgWatcher(st)
	if err != nil {
		return err
	}
	switch watcher.state {
	case bgWatcherStale:
		fmt.Fprintf(out, text.bgStaleFmt, st.PID)
		fmt.Fprintln(out, text.bgHintStart)
		return nil
	case bgWatcherHeldElsewhere:
		if watcher.ownerKnown {
			fmt.Fprintf(out, text.bgLockedElsewhereFmt+"\n", st.PID, watcher.ownerPID)
		} else {
			fmt.Fprintf(out, text.bgLockedElsewhereUnknownFmt+"\n", st.PID)
		}
		fmt.Fprintln(out, text.bgHintManage)
		return nil
	}
	fmt.Fprintf(out, text.bgRunningFmt, st.PID)
	fmt.Fprintf(out, "  %s: %s\n", text.bgFieldUptime, time.Since(st.StartedAt).Round(time.Second))
	fmt.Fprintf(out, "  %s: %s\n", text.bgFieldStarted, st.StartedAt.Format("2006-01-02 15:04:05"))
	fmt.Fprintf(out, "  %s: %s\n", text.bgFieldLogs, st.LogPath)
	printBgPingHistory(out, text, st)

	// Legacy state has only the selector: show it, but do not re-expand it
	// against today's config.
	if len(st.Accounts) == 0 {
		fmt.Fprintf(out, "  %s: %s%s\n", text.bgFieldWatching, st.Provider, dryRunNote(st.DryRun))
		fmt.Fprintln(out, text.bgHintManage)
		return nil
	}
	fmt.Fprintf(out, "  %s: %s%s\n", text.bgFieldWatching, strings.Join(st.Accounts, ", "), dryRunNote(st.DryRun))

	// State without store snapshots cannot be checked against the current
	// config, so its IDs are labels only.
	if len(st.AccountStores) == 0 {
		fmt.Fprintln(out, text.bgHintManage)
		return nil
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	accounts, err := cfg.Accounts()
	if err != nil {
		return err
	}
	byID := make(map[string]config.Account, len(accounts))
	for _, a := range accounts {
		byID[a.Key.String()] = a
	}

	// Per-account usage, the same view as `limitping status`, plus when the
	// watcher plans to ping that account again.
	fmt.Fprintln(out)
	for _, snap := range st.AccountStores {
		a, ok := byID[snap.ID]
		if !ok {
			fmt.Fprintf(out, text.bgAccountRemovedFmt, snap.ID)
			continue
		}
		if a.CredentialDir != snap.CredentialDir || a.DefaultStore != snap.DefaultStore {
			fmt.Fprintf(out, text.bgAccountStoreChangedFmt, snap.ID)
			continue
		}
		p := buildProvider(a)
		id := a.Key.String()
		spendCh := make(chan *spend.Summary, 1)
		go func() { spendCh <- localSpend(ctx, a) }()

		rctx, cancel := context.WithTimeout(ctx, bgUsageTimeout)
		u, uerr := p.ReadUsage(rctx)
		cancel()
		sum := <-spendCh
		if uerr != nil {
			fmt.Fprintf(out, text.statusErrorFmt, id, localizedProviderError(text, uerr))
			fmt.Fprintln(out)
			continue
		}
		printUsageBody(out, text, u, a, false, cfg.UsageDisplay, sum)
		if advice := hooksAdvice(text, a); advice != "" {
			fmt.Fprint(out, advice)
		}
		// The provider's own next planned ping, with the one-time align_start
		// anchor folded in (scheduler.NextPing).
		if target, terr := makeTarget(p); terr == nil {
			at := scheduler.NextPing(target, u, cfg, time.Now())
			fmt.Fprintf(out, text.bgNextPingFmt, text.bgFieldNextPing, at.Local().Format("2006-01-02 15:04:05"), fmtDur(text, time.Until(at)))
		}
		fmt.Fprintln(out)
	}

	fmt.Fprintln(out, text.bgHintManage)
	return nil
}

func printBgPingHistory(out io.Writer, text cliText, st bgState) {
	fmt.Fprintf(out, "  %s: ", text.bgFieldPings)

	logPath := st.LogPath
	if logPath == "" {
		var err error
		logPath, err = bgLogPath()
		if err != nil {
			fmt.Fprintf(out, "error: %v\n", err)
			return
		}
	}

	history, err := readBgPingHistory(logPath, st.StartedAt)
	if err != nil {
		fmt.Fprintf(out, "error: %v\n", err)
		return
	}
	if history.total() == 0 {
		fmt.Fprintln(out, text.bgPingNone)
		return
	}

	fmt.Fprintf(out, text.bgPingSummaryFmt, history.total(), history.Succeeded, history.Failed, history.DryRun)
	attempts := history.Attempts
	if len(attempts) > bgPingHistoryLimit {
		fmt.Fprintf(out, "    "+text.bgPingShowingLastFmt+"\n", bgPingHistoryLimit)
		attempts = attempts[len(attempts)-bgPingHistoryLimit:]
	}
	for _, attempt := range attempts {
		fmt.Fprintf(out, "    %s  %-7s  %s\n",
			attempt.At.Local().Format("2006-01-02 15:04:05"),
			attempt.Provider,
			localizedBgPingStatus(text, attempt.Status))
	}
}

func readBgPingHistory(logPath string, since time.Time) (bgPingHistory, error) {
	f, err := os.Open(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return bgPingHistory{}, nil
		}
		return bgPingHistory{}, err
	}
	defer f.Close()
	return scanBgPingHistory(f, since)
}

func scanBgPingHistory(r io.Reader, since time.Time) (bgPingHistory, error) {
	var history bgPingHistory
	if !since.IsZero() {
		since = since.Truncate(time.Second)
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		attempt, ok := parseBgPingAttempt(sc.Text())
		if !ok {
			continue
		}
		if !since.IsZero() && attempt.At.Before(since) {
			continue
		}
		history.Attempts = append(history.Attempts, attempt)
		switch attempt.Status {
		case bgPingSucceeded:
			history.Succeeded++
		case bgPingFailed:
			history.Failed++
		case bgPingDryRun:
			history.DryRun++
		}
	}
	if err := sc.Err(); err != nil {
		return bgPingHistory{}, err
	}
	return history, nil
}

func parseBgPingAttempt(line string) (bgPingAttempt, bool) {
	at, provider, msg, ok := parseBgLogLine(line)
	if !ok {
		return bgPingAttempt{}, false
	}

	var status bgPingStatus
	switch {
	case strings.Contains(msg, "DRY-RUN would ping now:"):
		status = bgPingDryRun
	case strings.Contains(msg, "dry-run ping failed:"):
		status = bgPingFailed
	case strings.Contains(msg, "ping failed:"):
		status = bgPingFailed
	case strings.Contains(msg, "ping sent, new window started"):
		status = bgPingSucceeded
	default:
		return bgPingAttempt{}, false
	}

	return bgPingAttempt{
		At:       at,
		Provider: provider,
		Status:   status,
	}, true
}

func parseBgLogLine(line string) (time.Time, string, string, bool) {
	if len(line) < len("2006/01/02 15:04:05 [x] ") {
		return time.Time{}, "", "", false
	}
	at, err := time.ParseInLocation("2006/01/02 15:04:05", line[:19], time.Local)
	if err != nil {
		return time.Time{}, "", "", false
	}
	rest := strings.TrimSpace(line[19:])
	if !strings.HasPrefix(rest, "[") {
		return time.Time{}, "", "", false
	}
	end := strings.Index(rest, "]")
	if end <= 1 {
		return time.Time{}, "", "", false
	}
	provider := rest[1:end]
	msg := strings.TrimSpace(rest[end+1:])
	if msg == "" {
		return time.Time{}, "", "", false
	}
	return at, provider, msg, true
}

func localizedBgPingStatus(text cliText, status bgPingStatus) string {
	switch status {
	case bgPingSucceeded:
		return text.bgPingSucceeded
	case bgPingFailed:
		return text.bgPingFailed
	case bgPingDryRun:
		return text.bgPingDryRun
	default:
		return string(status)
	}
}

// runBgStop terminates the background watcher gracefully.
func runBgStop(out io.Writer) error {
	releaseLock, err := acquireBgLifecycleLock()
	if err != nil {
		return err
	}
	defer releaseLock()

	text := localizedText()
	st, ok := readBgState()
	if !ok {
		fmt.Fprintln(out, text.bgNotRunning)
		return nil
	}
	watcher, err := inspectBgWatcher(st)
	if err != nil {
		return err
	}
	switch watcher.state {
	case bgWatcherStale:
		_ = removeBgState()
		fmt.Fprintf(out, text.bgStopWasStaleFmt, st.PID)
		return nil
	case bgWatcherHeldElsewhere:
		if watcher.ownerKnown {
			fmt.Fprintf(out, text.bgLockedElsewhereFmt+"\n", st.PID, watcher.ownerPID)
		} else {
			fmt.Fprintf(out, text.bgLockedElsewhereUnknownFmt+"\n", st.PID)
		}
		return nil
	}
	if err := terminateProcess(st.PID); err != nil {
		if processGone(err) {
			// The watcher exited between the identity check and the signal.
			_ = removeBgState()
			fmt.Fprintf(out, text.bgStoppedFmt, st.PID)
			return nil
		}
		return fmt.Errorf("stopping pid %d: %w", st.PID, err)
	}
	// watch handles SIGTERM via signal.NotifyContext, releasing its account locks
	// on exit. Poll identity, not just the pid: lock-free means exited, and this
	// also avoids treating an unreaped zombie as running.
	deadline := time.Now().Add(bgStopTimeout)
	for {
		watcher, err := inspectBgWatcher(st)
		if err != nil {
			return err
		}
		if watcher.state == bgWatcherStale {
			break
		}
		if !time.Now().Before(deadline) {
			fmt.Fprintf(out, text.bgStopTimeoutFmt, st.PID)
			return nil
		}
		time.Sleep(bgStopPollInterval)
	}
	_ = removeBgState()
	fmt.Fprintf(out, text.bgStoppedFmt, st.PID)
	return nil
}

// runBgLogs prints the tail of the background watcher's log, optionally following.
func runBgLogs(out io.Writer, lines int, follow bool) error {
	logPath, err := bgLogPath()
	if err != nil {
		return err
	}
	f, err := os.Open(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintf(out, localizedText().bgNoLogYetFmt, logPath)
			return nil
		}
		return err
	}
	defer f.Close()

	if err := printLastLines(out, f, lines); err != nil {
		return err
	}
	if !follow {
		return nil
	}
	return followFile(out, f)
}

// printLastLines writes the final n lines of f and leaves f positioned at EOF so
// a follower can continue from there. n <= 0 prints nothing.
func printLastLines(out io.Writer, f *os.File, n int) error {
	if n <= 0 {
		_, err := f.Seek(0, io.SeekEnd)
		return err
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	ring := make([]string, 0, n)
	for sc.Scan() {
		if len(ring) == n {
			ring = ring[1:]
		}
		ring = append(ring, sc.Text())
	}
	if err := sc.Err(); err != nil {
		return err
	}
	for _, line := range ring {
		fmt.Fprintln(out, line)
	}
	return nil
}

// followFile streams content appended to f (already positioned at EOF) until the
// process is interrupted, like `tail -f`.
func followFile(out io.Writer, f *os.File) error {
	reader := bufio.NewReader(f)
	poll := bgLogFollowInitialPoll
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			fmt.Fprint(out, line)
			poll = bgLogFollowInitialPoll
		}
		switch err {
		case nil:
			continue
		case io.EOF:
			time.Sleep(poll)
			if poll < bgLogFollowMaxPoll {
				poll *= 2
				if poll > bgLogFollowMaxPoll {
					poll = bgLogFollowMaxPoll
				}
			}
		default:
			return err
		}
	}
}

// dryRunNote returns a human-readable suffix for the dry-run flag.
func dryRunNote(dryRun bool) string {
	if dryRun {
		return " (dry-run)"
	}
	return ""
}

func bgStatePath() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, bgStateName), nil
}

func bgLogPath() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, bgLogName), nil
}

// readBgState loads the persisted state; ok is false when it's missing or invalid.
func readBgState() (bgState, bool) {
	path, err := bgStatePath()
	if err != nil {
		return bgState{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return bgState{}, false
	}
	var st bgState
	if err := json.Unmarshal(data, &st); err != nil || st.PID <= 0 {
		return bgState{}, false
	}
	return st, true
}

func writeBgState(st bgState) error {
	path, err := bgStatePath()
	if err != nil {
		return err
	}
	return writeJSONAtomic(path, st, 0o600)
}

// writeJSONAtomic replaces path with v: the content becomes visible all at once
// and carries the requested permissions. The temp file is created in the target
// directory so publication is a same-directory rename; on Windows that is
// MoveFileEx with MOVEFILE_REPLACE_EXISTING, which is acceptable here.
func writeJSONAtomic(path string, v any, mode os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // a no-op once renamed
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func removeBgState() error {
	path, err := bgStatePath()
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
