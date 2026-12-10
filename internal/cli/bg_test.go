package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/wavever/CCLimitPing/internal/config"
)

func testBinaryPath(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return exe
}

// isolateCLITestEnv points every per-user location at fresh temp directories so
// a test that spawns watch/bg can never touch the developer's real credential
// stores. Returns the temp home.
func isolateCLITestEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude-config"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex-home"))
	return home
}

// writeAccountConfig creates explicit default accounts with temp credential
// dirs, so selected providers never fall back to a native store.
func writeAccountConfig(t *testing.T, kinds ...string) string {
	t.Helper()
	cfgDir, err := config.Dir()
	if err != nil {
		t.Fatalf("config.Dir: %v", err)
	}
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatalf("MkdirAll config: %v", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	path := filepath.Join(cfgDir, "config.toml")
	for _, kind := range kinds {
		credDir := filepath.Join(home, "creds", kind)
		if err := os.MkdirAll(credDir, 0o700); err != nil {
			t.Fatalf("MkdirAll credential dir: %v", err)
		}
		entry := "[[" + kind + "]]\nname = \"default\"\ncredential_dir = " +
			strconv.Quote(credDir) + "\n\n"
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatalf("opening config: %v", err)
		}
		if _, err := f.WriteString(entry); err != nil {
			_ = f.Close()
			t.Fatalf("writing config: %v", err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("closing config: %v", err)
		}
	}
	return cfgDir
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestScanBgPingHistory(t *testing.T) {
	since := time.Date(2026, 6, 14, 4, 0, 2, 500*1000*1000, time.Local)
	log := strings.Join([]string{
		"2026/06/14 03:59:59 [codex] ping sent, new window started",
		"not a limitping log line",
		"2026/06/14 04:00:01 [codex] window reset — triggering ping now…",
		"2026/06/14 04:00:02 [codex] ping sent, new window started — 12 tokens",
		"2026/06/14 04:00:03 [claude] ping failed: boom (retry in 30s)",
		"2026/06/14 04:00:04 [codex] DRY-RUN would ping now: codex exec",
		"2026/06/14 04:00:05 [claude] dry-run ping failed: boom (retry in 30s)",
		"2026/06/14 04:00:06 [codex:work] ping sent, new window started — 7 tokens",
	}, "\n")

	got, err := scanBgPingHistory(strings.NewReader(log), since)
	if err != nil {
		t.Fatalf("scanBgPingHistory: %v", err)
	}
	if got.total() != 5 || got.Succeeded != 2 || got.Failed != 2 || got.DryRun != 1 {
		t.Fatalf("history counts = total %d succeeded %d failed %d dry-run %d, want 5/2/2/1",
			got.total(), got.Succeeded, got.Failed, got.DryRun)
	}

	want := []struct {
		at       string
		provider string
		status   bgPingStatus
	}{
		{"2026-06-14 04:00:02", "codex", bgPingSucceeded},
		{"2026-06-14 04:00:03", "claude", bgPingFailed},
		{"2026-06-14 04:00:04", "codex", bgPingDryRun},
		{"2026-06-14 04:00:05", "claude", bgPingFailed},
		{"2026-06-14 04:00:06", "codex:work", bgPingSucceeded},
	}
	if len(got.Attempts) != len(want) {
		t.Fatalf("attempts = %d, want %d", len(got.Attempts), len(want))
	}
	for i, w := range want {
		if got.Attempts[i].At.Format("2006-01-02 15:04:05") != w.at ||
			got.Attempts[i].Provider != w.provider ||
			got.Attempts[i].Status != w.status {
			t.Fatalf("attempt[%d] = %+v, want time %s provider %s status %s",
				i, got.Attempts[i], w.at, w.provider, w.status)
		}
	}
}

func TestParseBgLogLineKeepsColonInAccountID(t *testing.T) {
	at, id, msg, ok := parseBgLogLine("2026/06/14 04:00:06 [codex:work] ping sent, new window started")
	if !ok {
		t.Fatal("parseBgLogLine rejected an account-labelled line")
	}
	if id != "codex:work" {
		t.Fatalf("identity = %q, want codex:work", id)
	}
	if msg != "ping sent, new window started" {
		t.Fatalf("message = %q, want the ping text", msg)
	}
	if at.Format("2006-01-02 15:04:05") != "2026-06-14 04:00:06" {
		t.Fatalf("time = %s, want 2026-06-14 04:00:06", at)
	}
}

func TestRunBgStartDetachedSuccess(t *testing.T) {
	home := isolateCLITestEnv(t)
	cfgDir := writeAccountConfig(t, "codex")
	t.Setenv("LIMITPING_TEST_RUN_CLI", "1")
	marker := filepath.Join(home, "scheduler.entered")
	t.Setenv("LIMITPING_TEST_SCHEDULER_MARKER", marker)
	setLocale(t, "C")

	// Run `bg start` as a separate process so the detached watcher is
	// reparented when that launcher exits, as it is in real use. Dry-run and an
	// explicit temp credential dir keep it away from every native store.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, testBinaryPath(t), "bg", "start", "codex", "--dry-run")
	cmd.Env = os.Environ()
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("bg start: %v\n%s", err, out.String())
	}
	t.Cleanup(func() {
		var stop bytes.Buffer
		_ = runBgStop(&stop)
	})
	if !strings.Contains(out.String(), "Started background watch") {
		t.Fatalf("start output = %q, want success", out.String())
	}
	// Readiness alone is not success: the scheduler must actually be entered.
	waitForFile(t, marker)

	st, ok := readBgState()
	if !ok {
		t.Fatal("bg.json missing after a successful start")
	}
	if st.PID <= 0 {
		t.Fatalf("bg.json pid = %d, want a launched process", st.PID)
	}
	if got, want := strings.Join(st.Accounts, ","), "codex:default"; got != want {
		t.Fatalf("accounts = %q, want %q", got, want)
	}
	wantCred := filepath.Join(home, "creds", "codex")
	if len(st.AccountStores) != 1 || st.AccountStores[0].ID != "codex:default" ||
		st.AccountStores[0].DefaultStore || st.AccountStores[0].CredentialDir != wantCred {
		t.Fatalf("account_stores = %+v, want codex default at %s", st.AccountStores, wantCred)
	}
	if !strings.Contains(out.String(), cfgDir) {
		t.Fatalf("start output = %q, want log path under %s", out.String(), cfgDir)
	}

	var stopOut bytes.Buffer
	if err := runBgStop(&stopOut); err != nil {
		t.Fatalf("runBgStop: %v", err)
	}
	if !strings.Contains(stopOut.String(), "Stopped background watch") {
		t.Fatalf("stop output = %q, want stopped", stopOut.String())
	}
	if _, ok := readBgState(); ok {
		t.Fatal("bg.json survived a clean stop")
	}
}

func TestRunBgStartForegroundConflictHasNoFalseSuccess(t *testing.T) {
	isolateCLITestEnv(t)
	writeAccountConfig(t, "codex")
	t.Setenv("LIMITPING_TEST_RUN_CLI", "1")
	setLocale(t, "C")

	release, err := acquireWatchLocks([]config.AccountKey{{Kind: "codex", Name: "default"}}, false)
	if err != nil {
		t.Fatalf("foreground lock: %v", err)
	}
	defer release()

	var out bytes.Buffer
	err = runBgStart(context.Background(), &out, "codex", false)
	if err == nil {
		t.Fatal("runBgStart succeeded despite a foreground watcher holding the account lock")
	}
	if !strings.Contains(err.Error(), "codex:default") {
		t.Fatalf("start error = %q, want the conflicting account id", err)
	}
	if strings.Contains(out.String(), "Started background watch") {
		t.Fatalf("start output claimed success: %q", out.String())
	}
	if _, ok := readBgState(); ok {
		t.Fatal("bg.json was written after a failed start")
	}
}

func TestRunBgStartStartupFailureCleansTransaction(t *testing.T) {
	isolateCLITestEnv(t)
	writeAccountConfig(t, "codex")
	t.Setenv("LIMITPING_TEST_RUN_CLI", "1")
	setLocale(t, "C")

	release, err := acquireWatchLocks([]config.AccountKey{{Kind: "codex", Name: "default"}}, false)
	if err != nil {
		t.Fatalf("foreground lock: %v", err)
	}
	defer release()

	if err := runBgStart(context.Background(), io.Discard, "codex", false); err == nil {
		t.Fatal("runBgStart succeeded despite the startup lock failure")
	}

	cfgDir, err := config.Dir()
	if err != nil {
		t.Fatalf("config.Dir: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(cfgDir, bgStartDirName))
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("reading bg-start: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("bg-start has %d leftover entries, want none", len(entries))
	}
}

func TestWatchParentEOFNeverReachesScheduler(t *testing.T) {
	home := isolateCLITestEnv(t)
	writeAccountConfig(t, "codex")
	t.Setenv("LIMITPING_TEST_RUN_CLI", "1")
	marker := filepath.Join(home, "scheduler.entered")
	t.Setenv("LIMITPING_TEST_SCHEDULER_MARKER", marker)
	setLocale(t, "C")

	cfgDir, err := config.Dir()
	if err != nil {
		t.Fatalf("config.Dir: %v", err)
	}
	txnDir := filepath.Join(cfgDir, bgStartDirName, "txn")
	if err := os.MkdirAll(txnDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, testBinaryPath(t), "watch", "codex", "--"+bgStartDirFlagName, txnDir)
	cmd.Env = os.Environ()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	var logs bytes.Buffer
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting watch: %v", err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	waitForReadySuccess(t, txnDir)
	if err := stdin.Close(); err != nil {
		t.Fatalf("closing commit pipe: %v", err)
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		t.Fatalf("watch did not exit after parent EOF:\n%s", logs.String())
	}
	if waitErr == nil {
		t.Fatalf("watch exited successfully without a commit:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "background start was not committed") {
		t.Fatalf("watch error = %q, want the uncommitted-start cause", logs.String())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("scheduler marker exists after parent EOF: %v", err)
	}
	if strings.Contains(logs.String(), "watching [") {
		t.Fatalf("scheduler ran after parent EOF:\n%s", logs.String())
	}
}

func TestBgMetadataWriteFailureNeverReachesScheduler(t *testing.T) {
	home := isolateCLITestEnv(t)
	writeAccountConfig(t, "codex")
	t.Setenv("LIMITPING_TEST_RUN_CLI", "1")
	marker := filepath.Join(home, "scheduler.entered")
	t.Setenv("LIMITPING_TEST_SCHEDULER_MARKER", marker)
	setLocale(t, "C")

	cfgDir, err := config.Dir()
	if err != nil {
		t.Fatalf("config.Dir: %v", err)
	}
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	// A directory where bg.json should go makes the atomic rename fail.
	if err := os.Mkdir(filepath.Join(cfgDir, bgStateName), 0o755); err != nil {
		t.Fatalf("blocking bg.json: %v", err)
	}

	var out bytes.Buffer
	err = runBgStart(context.Background(), &out, "codex", false)
	if err == nil {
		t.Fatal("runBgStart succeeded although bg.json could not be written")
	}
	if !strings.Contains(err.Error(), "recording background state") {
		t.Fatalf("start error = %q, want the metadata write cause", err)
	}
	if strings.Contains(out.String(), "Started background watch") {
		t.Fatalf("start output claimed success: %q", out.String())
	}
	logs, err := os.ReadFile(filepath.Join(cfgDir, bgLogName))
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("reading bg log: %v", err)
	}
	if strings.Contains(string(logs), "watching [") {
		t.Fatalf("scheduler ran despite the metadata write failure:\n%s", logs)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("scheduler marker exists after metadata failure: %v", err)
	}
}

func TestBgCommitCutoffAbortsAfterDelayedMetadata(t *testing.T) {
	home := isolateCLITestEnv(t)
	writeAccountConfig(t, "codex")
	t.Setenv("LIMITPING_TEST_RUN_CLI", "1")
	t.Setenv(bgTestMetadataDelayEnv, (bgCommitCutoff + 100*time.Millisecond).String())
	marker := filepath.Join(home, "scheduler.entered")
	t.Setenv("LIMITPING_TEST_SCHEDULER_MARKER", marker)
	setLocale(t, "C")

	var out bytes.Buffer
	err := runBgStart(context.Background(), &out, "codex", true)
	if err == nil {
		t.Fatal("runBgStart succeeded after missing the commit cutoff")
	}
	if !strings.Contains(err.Error(), "commit cutoff") {
		t.Fatalf("start error = %q, want the commit cutoff cause", err)
	}
	if strings.Contains(out.String(), "Started background watch") {
		t.Fatalf("start output claimed success: %q", out.String())
	}
	if _, ok := readBgState(); ok {
		t.Fatal("bg.json survived a missed commit cutoff")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("scheduler marker exists after a missed cutoff: %v", err)
	}
}

func TestBgStatusShowsRemovedAccount(t *testing.T) {
	isolateCLITestEnv(t)
	setLocale(t, "C")

	key := config.AccountKey{Kind: "claude", Name: "gone"}
	release, err := acquireWatchLocks([]config.AccountKey{key}, false)
	if err != nil {
		t.Fatalf("watch lock: %v", err)
	}
	defer release()

	st := bgState{
		PID:           os.Getpid(),
		Provider:      "all",
		StartedAt:     time.Now(),
		Accounts:      []string{"claude:gone"},
		AccountStores: []bgAccountStore{{ID: "claude:gone", DefaultStore: true}},
	}
	if err := writeBgState(st); err != nil {
		t.Fatalf("writeBgState: %v", err)
	}

	var out bytes.Buffer
	if err := runBgStatus(context.Background(), &out); err != nil {
		t.Fatalf("runBgStatus: %v", err)
	}
	if !strings.Contains(out.String(), "claude:gone: removed from config") {
		t.Fatalf("status output = %q, want removed-account message", out.String())
	}
}

func TestBgStatusShowsChangedCredentialStore(t *testing.T) {
	home := isolateCLITestEnv(t)
	writeAccountConfig(t, "claude")
	setLocale(t, "C")

	oldStore := filepath.Join(t.TempDir(), "old")
	newStore := filepath.Join(home, "creds", "claude")

	key := config.AccountKey{Kind: "claude", Name: "default"}
	release, err := acquireWatchLocks([]config.AccountKey{key}, false)
	if err != nil {
		t.Fatalf("watch lock: %v", err)
	}
	defer release()

	st := bgState{
		PID:           os.Getpid(),
		Provider:      "all",
		StartedAt:     time.Now(),
		Accounts:      []string{"claude:default"},
		AccountStores: []bgAccountStore{{ID: "claude:default", CredentialDir: oldStore}},
	}
	if err := writeBgState(st); err != nil {
		t.Fatalf("writeBgState: %v", err)
	}

	var out bytes.Buffer
	if err := runBgStatus(context.Background(), &out); err != nil {
		t.Fatalf("runBgStatus: %v", err)
	}
	if !strings.Contains(out.String(), "claude:default: credential store changed") {
		t.Fatalf("status output = %q (new store %s), want changed-store message", out.String(), newStore)
	}
}

func TestBgStatusLegacyStateIsSelectorOnly(t *testing.T) {
	isolateCLITestEnv(t)
	setLocale(t, "C")

	st := bgState{PID: os.Getpid(), Provider: "all", StartedAt: time.Now()}
	if err := writeBgState(st); err != nil {
		t.Fatalf("writeBgState: %v", err)
	}

	var out bytes.Buffer
	if err := runBgStatus(context.Background(), &out); err != nil {
		t.Fatalf("runBgStatus: %v", err)
	}
	if !strings.Contains(out.String(), "watching: all") {
		t.Fatalf("legacy status output = %q, want the recorded selector", out.String())
	}
	if strings.Contains(out.String(), "removed from config") {
		t.Fatalf("legacy status expanded today's config: %q", out.String())
	}
}

func TestBgStatusStaleIsReadOnly(t *testing.T) {
	isolateCLITestEnv(t)
	setLocale(t, "C")

	st := bgState{PID: 999999, Provider: "all", StartedAt: time.Now()}
	if err := writeBgState(st); err != nil {
		t.Fatalf("writeBgState: %v", err)
	}

	var out bytes.Buffer
	if err := runBgStatus(context.Background(), &out); err != nil {
		t.Fatalf("runBgStatus: %v", err)
	}
	if !strings.Contains(out.String(), "stale pid 999999") {
		t.Fatalf("status output = %q, want stale report", out.String())
	}
	if _, ok := readBgState(); !ok {
		t.Fatal("bg status deleted stale metadata; only start/stop may")
	}
}

// TestBgStopHelper ignores SIGTERM so the stop timeout path can be exercised.
func TestBgStopHelper(t *testing.T) {
	if os.Getenv("LIMITPING_BG_STOP_HELPER") != "1" {
		t.Skip("not a bg-stop helper process")
	}
	signal.Ignore(syscall.SIGTERM)
	pidPath := os.Getenv("LIMITPING_BG_STOP_PIDFILE")
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatalf("writing pid file: %v", err)
	}
	time.Sleep(30 * time.Second)
}

func TestRunBgStopTimeoutRetainsState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SIGTERM-ignoring stop fixture is Unix-only")
	}
	isolateCLITestEnv(t)
	setLocale(t, "C")

	pidPath := filepath.Join(t.TempDir(), "pid")
	cmd := exec.Command(testBinaryPath(t), "-test.run=^TestBgStopHelper$")
	cmd.Env = append(os.Environ(),
		"LIMITPING_TEST_PRESERVE_ENV=1",
		"LIMITPING_BG_STOP_HELPER=1",
		"LIMITPING_BG_STOP_PIDFILE="+pidPath,
	)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting stop helper: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	pid := waitForPidFile(t, pidPath)

	if err := writeBgState(bgState{PID: pid, Provider: "all", StartedAt: time.Now()}); err != nil {
		t.Fatalf("writeBgState: %v", err)
	}

	var out bytes.Buffer
	if err := runBgStop(&out); err != nil {
		t.Fatalf("runBgStop: %v", err)
	}
	if !strings.Contains(out.String(), "did not exit within 5s; state retained") {
		t.Fatalf("stop output = %q, want timeout message", out.String())
	}
	st, ok := readBgState()
	if !ok || st.PID != pid {
		t.Fatalf("bg.json = %+v (ok %t), want retained state for pid %d", st, ok, pid)
	}
}

func TestRunBgStartConcurrentDisjointSelectionsSerialized(t *testing.T) {
	isolateCLITestEnv(t)
	writeAccountConfig(t, "claude", "codex")
	t.Setenv("LIMITPING_TEST_RUN_CLI", "1")
	setLocale(t, "C")

	type result struct {
		selector string
		err      error
		out      string
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, selector := range []string{"claude", "codex"} {
		go func(selector string) {
			<-start
			var out bytes.Buffer
			err := runBgStart(context.Background(), &out, selector, true)
			results <- result{selector: selector, err: err, out: out.String()}
		}(selector)
	}
	close(start)

	successes := 0
	var winner string
	for i := 0; i < 2; i++ {
		r := <-results
		if r.err == nil {
			successes++
			winner = r.selector
			continue
		}
		if !strings.Contains(r.err.Error(), "already running") {
			t.Fatalf("%s start error = %q, want serialized already-running", r.selector, r.err)
		}
		if strings.Contains(r.out, "Started background watch") {
			t.Fatalf("%s failed start claimed success: %q", r.selector, r.out)
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent disjoint starts succeeded %d times, want exactly 1", successes)
	}
	t.Cleanup(func() {
		var stop bytes.Buffer
		_ = runBgStop(&stop)
	})

	st, ok := readBgState()
	if !ok {
		t.Fatal("bg.json missing after the winning start")
	}
	if got := strings.Join(st.Accounts, ","); got != winner+":default" {
		t.Fatalf("bg.json accounts = %q, want %s:default", got, winner)
	}
	watcher, err := inspectBgWatcher(st)
	if err != nil {
		t.Fatalf("inspectBgWatcher: %v", err)
	}
	if watcher.state != bgWatcherAlive {
		t.Fatalf("winner is not alive by account-lock identity: %+v", watcher)
	}
}

func TestRunBgStartAndStopConcurrentDisjointSelectionsSerialized(t *testing.T) {
	isolateCLITestEnv(t)
	writeAccountConfig(t, "claude", "codex")
	t.Setenv("LIMITPING_TEST_RUN_CLI", "1")
	setLocale(t, "C")

	// Start codex, then race a stop against a start of the disjoint claude
	// selection. bg.lock must serialize them; account locks alone cannot.
	if err := runBgStart(context.Background(), io.Discard, "codex", true); err != nil {
		t.Fatalf("starting codex: %v", err)
	}
	t.Cleanup(func() {
		var stop bytes.Buffer
		_ = runBgStop(&stop)
	})

	start := make(chan struct{})
	var wg sync.WaitGroup
	var startErr, stopErr error
	var startOut, stopOut bytes.Buffer
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		startErr = runBgStart(context.Background(), &startOut, "claude", true)
	}()
	go func() {
		defer wg.Done()
		<-start
		stopErr = runBgStop(&stopOut)
	}()
	close(start)
	wg.Wait()

	if stopErr != nil {
		t.Fatalf("concurrent stop: %v", stopErr)
	}
	if !strings.Contains(stopOut.String(), "Stopped background watch") {
		t.Fatalf("stop output = %q, want a clean stop", stopOut.String())
	}
	if startErr != nil && !strings.Contains(startErr.Error(), "already running") {
		t.Fatalf("concurrent start error = %q, want nil or already-running", startErr)
	}
	if startErr != nil && strings.Contains(startOut.String(), "Started background watch") {
		t.Fatalf("failed concurrent start claimed success: %q", startOut.String())
	}

	// Whichever order the lock granted, codex must not survive, and a running
	// watcher can only be the newly started claude selection.
	st, ok := readBgState()
	if !ok {
		return
	}
	if got := strings.Join(st.Accounts, ","); got != "claude:default" {
		t.Fatalf("bg.json accounts = %q, want either none or claude:default", got)
	}
	watcher, err := inspectBgWatcher(st)
	if err != nil {
		t.Fatalf("inspectBgWatcher: %v", err)
	}
	if watcher.state != bgWatcherAlive {
		t.Fatalf("claude watcher is not alive by account-lock identity: %+v", watcher)
	}
}

func waitForReadySuccess(t *testing.T, dir string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if ready, ok := readBgReady(dir); ok {
			if ready.Error != "" {
				t.Fatalf("watcher published a startup error instead of readiness: %s", ready.Error)
			}
			if ready.PID <= 0 {
				t.Fatalf("watcher readiness has invalid pid %d", ready.PID)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for ready.json")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForPidFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
			if err != nil || pid <= 0 {
				t.Fatalf("invalid pid file %q", data)
			}
			return pid
		}
		if !os.IsNotExist(err) {
			t.Fatalf("reading pid file: %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for pid file")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
