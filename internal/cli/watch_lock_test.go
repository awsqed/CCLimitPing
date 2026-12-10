package cli

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wavever/CCLimitPing/internal/config"
)

// TestWatchLockHelper is re-executed by the lock tests as a separate process.
// It acquires the requested locks, reports the result, and then holds them
// until its stdin closes.
func TestWatchLockHelper(t *testing.T) {
	spec := os.Getenv("LIMITPING_WATCH_LOCK_KEYS")
	if spec == "" {
		t.Skip("not a watch-lock helper process")
	}
	resultPath := os.Getenv("LIMITPING_WATCH_LOCK_RESULT")
	writeResult := func(s string) {
		if err := writeTestResultAtomic(resultPath, s); err != nil {
			t.Fatalf("writing helper result: %v", err)
		}
	}

	keys := make([]config.AccountKey, 0)
	for _, id := range strings.Split(spec, ",") {
		key, err := config.ParseAccountKey(id)
		if err != nil {
			writeResult("error:" + err.Error())
			return
		}
		keys = append(keys, key)
	}
	release, err := acquireWatchLocks(keys, os.Getenv("LIMITPING_WATCH_LOCK_DRY_RUN") == "1")
	if err != nil {
		writeResult("error:" + err.Error())
		return
	}
	if os.Getenv("LIMITPING_WATCH_LOCK_SPAWN_DESCENDANT") == "1" {
		desc := exec.Command(os.Args[0], "-test.run=^TestWatchLockDescendant$")
		desc.Env = append(os.Environ(),
			"LIMITPING_WATCH_LOCK_DESCENDANT=1",
			"LIMITPING_WATCH_LOCK_DESCENDANT_PIDFILE="+os.Getenv("LIMITPING_WATCH_LOCK_DESCENDANT_PIDFILE"),
		)
		desc.Stdout = io.Discard
		desc.Stderr = io.Discard
		if err := desc.Start(); err != nil {
			writeResult("error:starting descendant: " + err.Error())
			release()
			return
		}
	}
	writeResult("ok")
	_, _ = io.Copy(io.Discard, os.Stdin)
	release()
}

// TestWatchLockDescendant outlives its lock-owning parent to prove the OS lock
// is not inherited across process creation.
func TestWatchLockDescendant(t *testing.T) {
	if os.Getenv("LIMITPING_WATCH_LOCK_DESCENDANT") != "1" {
		t.Skip("not a watch-lock descendant process")
	}
	pidPath := os.Getenv("LIMITPING_WATCH_LOCK_DESCENDANT_PIDFILE")
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatalf("writing descendant pid file: %v", err)
	}
	time.Sleep(30 * time.Second)
}

func writeTestResultAtomic(path, s string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".result-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.WriteString(s); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

type lockHelperProcess struct {
	cmd               *exec.Cmd
	stdin             io.WriteCloser
	result            string
	descendantPIDPath string
}

func startLockHelper(t *testing.T, keys []config.AccountKey, dryRun bool) *lockHelperProcess {
	return startLockHelperOpts(t, keys, dryRun, false)
}

func startLockHelperWithDescendant(t *testing.T, keys []config.AccountKey, dryRun bool) *lockHelperProcess {
	return startLockHelperOpts(t, keys, dryRun, true)
}

func startLockHelperOpts(t *testing.T, keys []config.AccountKey, dryRun, spawnDescendant bool) *lockHelperProcess {
	t.Helper()
	dir := t.TempDir()
	result := filepath.Join(dir, "result")
	ids := make([]string, len(keys))
	for i, key := range keys {
		ids[i] = key.String()
	}
	cmd := exec.Command(testBinaryPath(t), "-test.run=^TestWatchLockHelper$")
	cmd.Env = append(os.Environ(),
		"LIMITPING_TEST_PRESERVE_ENV=1",
		"LIMITPING_WATCH_LOCK_KEYS="+strings.Join(ids, ","),
		"LIMITPING_WATCH_LOCK_RESULT="+result,
	)
	if dryRun {
		cmd.Env = append(cmd.Env, "LIMITPING_WATCH_LOCK_DRY_RUN=1")
	}
	descendantPIDPath := ""
	if spawnDescendant {
		descendantPIDPath = filepath.Join(dir, "descendant.pid")
		cmd.Env = append(cmd.Env,
			"LIMITPING_WATCH_LOCK_SPAWN_DESCENDANT=1",
			"LIMITPING_WATCH_LOCK_DESCENDANT_PIDFILE="+descendantPIDPath,
		)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting lock helper: %v", err)
	}
	return &lockHelperProcess{
		cmd:               cmd,
		stdin:             stdin,
		result:            result,
		descendantPIDPath: descendantPIDPath,
	}
}

func (h *lockHelperProcess) readResult(t *testing.T) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		data, err := os.ReadFile(h.result)
		if err == nil {
			return string(data)
		}
		if !os.IsNotExist(err) {
			t.Fatalf("reading helper result: %v", err)
		}
		if time.Now().After(deadline) {
			_ = h.cmd.Process.Kill()
			_ = h.cmd.Wait()
			t.Fatal("timed out waiting for lock helper result")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (h *lockHelperProcess) release() {
	_ = h.stdin.Close()
	done := make(chan struct{})
	go func() {
		_ = h.cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = h.cmd.Process.Kill()
		<-done
	}
}

func TestAcquireWatchLocksDisjointOwnership(t *testing.T) {
	isolateCLITestEnv(t)
	a := config.AccountKey{Kind: "claude", Name: "default"}
	b := config.AccountKey{Kind: "codex", Name: "default"}

	releaseA, err := acquireWatchLocks([]config.AccountKey{a}, false)
	if err != nil {
		t.Fatalf("acquire A: %v", err)
	}
	defer releaseA()

	helper := startLockHelper(t, []config.AccountKey{b}, false)
	defer helper.release()
	if got := helper.readResult(t); got != "ok" {
		t.Fatalf("helper acquiring B = %q, want ok", got)
	}

	if _, err := acquireWatchLocks([]config.AccountKey{b}, false); err == nil {
		t.Fatal("acquiring B while the helper holds it succeeded, want contention")
	} else if !strings.Contains(err.Error(), "codex:default") {
		t.Fatalf("contention error = %q, want the conflicting account ID", err)
	}

	releaseB, err := acquireWatchLocks([]config.AccountKey{a, b}, false)
	if err == nil {
		releaseB()
		t.Fatal("acquiring both while the helper holds B succeeded, want contention")
	}
}

func TestAcquireWatchLocksOverlappingSetRollsBack(t *testing.T) {
	isolateCLITestEnv(t)
	a := config.AccountKey{Kind: "claude", Name: "default"}
	b := config.AccountKey{Kind: "codex", Name: "default"}

	helper := startLockHelper(t, []config.AccountKey{b}, false)
	defer helper.release()
	if got := helper.readResult(t); got != "ok" {
		t.Fatalf("helper acquiring B = %q, want ok", got)
	}

	if _, err := acquireWatchLocks([]config.AccountKey{a, b}, false); err == nil {
		t.Fatal("overlapping set acquired despite B being held")
	}

	// A was taken before B failed; rollback must have released it.
	releaseA, err := acquireWatchLocks([]config.AccountKey{a}, false)
	if err != nil {
		t.Fatalf("acquiring A after rolled-back overlap: %v", err)
	}
	releaseA()
}

func TestAcquireWatchLocksSimultaneousStart(t *testing.T) {
	isolateCLITestEnv(t)
	key := config.AccountKey{Kind: "codex", Name: "work"}

	const attempts = 4
	helpers := make([]*lockHelperProcess, attempts)
	for i := range helpers {
		helpers[i] = startLockHelper(t, []config.AccountKey{key}, false)
	}

	successes := 0
	for i, helper := range helpers {
		got := helper.readResult(t)
		switch {
		case got == "ok":
			successes++
		case strings.Contains(got, "codex:work"):
			// Expected contention; the error names the owner.
		default:
			t.Errorf("helper %d result = %q, want ok or contention for codex:work", i, got)
		}
	}
	if successes != 1 {
		t.Fatalf("%d helpers acquired the same lock, want exactly 1", successes)
	}
	for _, helper := range helpers {
		helper.release()
	}
}

func TestAcquireWatchLocksReacquireAfterProcessDeath(t *testing.T) {
	isolateCLITestEnv(t)
	key := config.AccountKey{Kind: "claude", Name: "work"}

	helper := startLockHelperWithDescendant(t, []config.AccountKey{key}, true)
	if got := helper.readResult(t); got != "ok" {
		t.Fatalf("helper acquiring the lock = %q, want ok", got)
	}
	descendant := waitForPidFile(t, helper.descendantPIDPath)
	t.Cleanup(func() {
		if p, err := os.FindProcess(descendant); err == nil {
			_ = p.Kill()
		}
	})
	if !processAlive(descendant) {
		t.Fatalf("lock owner's descendant pid %d is not alive", descendant)
	}
	if err := helper.cmd.Process.Kill(); err != nil {
		t.Fatalf("killing lock helper: %v", err)
	}
	_ = helper.stdin.Close()
	_ = helper.cmd.Wait()

	// The lock-owning process is gone but its descendant is still running. If
	// the lock had been inherited across exec, this would fail.
	release, err := acquireWatchLocks([]config.AccountKey{key}, false)
	if err != nil {
		t.Fatalf("reacquiring after process death with a live descendant: %v", err)
	}
	release()
}

func TestAcquireWatchLocksMetadataAndFiles(t *testing.T) {
	isolateCLITestEnv(t)
	key := config.AccountKey{Kind: "claude", Name: "work"}

	release, err := acquireWatchLocks([]config.AccountKey{key}, true)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	cfgDir, err := config.Dir()
	if err != nil {
		t.Fatalf("config.Dir: %v", err)
	}
	path := filepath.Join(cfgDir, "watch", "claude", "acct-work", watchLockName)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("lock file missing: %v", err)
	}

	_, err = acquireWatchLocks([]config.AccountKey{key}, false)
	if err == nil {
		t.Fatal("second acquisition succeeded, want contention")
	}
	for _, want := range []string{"claude:work", "pid", "dry-run"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("contention error = %q, want %q", err, want)
		}
	}

	release()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("lock file was removed on release: %v", err)
	}
	release, err = acquireWatchLocks([]config.AccountKey{key}, false)
	if err != nil {
		t.Fatalf("reacquire after release: %v", err)
	}
	release()
}
