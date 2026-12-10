package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/wavever/CCLimitPing/internal/config"
)

const (
	// watchLockName is the per-account ownership file. The file itself is never
	// unlinked; the OS lock on it is what makes a second watcher fail.
	watchLockName = "watch.lock"
	// bgLockName serializes managed start/stop around bg.json.
	bgLockName = "bg.lock"
)

// errWatchLockHeld means another process holds the OS lock. acquireWatchLocks
// turns it into a user-facing contention error naming the account.
var errWatchLockHeld = errors.New("watch lock held")

// watchLockState is diagnostic metadata written beside the OS lock. It is never
// used to decide ownership; the lock itself is authoritative.
type watchLockState struct {
	PID       int       `json:"pid"`
	ID        string    `json:"id"`
	DryRun    bool      `json:"dry_run"`
	StartedAt time.Time `json:"started_at"`
}

// acquireWatchLocks takes one nonblocking OS lock per distinct account key, in
// sorted full-ID order. Any failure rolls back every lock already taken, so the
// caller either owns the whole selection or none of it. The returned release
// function unlocks and closes the files but never removes them.
func acquireWatchLocks(keys []config.AccountKey, dryRun bool) (func(), error) {
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}

	ordered := distinctSortedKeys(keys)
	if len(ordered) == 0 {
		return func() {}, nil
	}

	type heldLock struct {
		key  config.AccountKey
		path string
		file *os.File
	}
	held := make([]heldLock, 0, len(ordered))
	release := func() {
		for i := len(held) - 1; i >= 0; i-- {
			_ = unlockFile(held[i].file)
			_ = held[i].file.Close()
		}
		held = held[:0]
	}

	for _, key := range ordered {
		path := watchLockPath(dir, key)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			release()
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			release()
			return nil, err
		}
		if err := lockFile(f, true); err != nil {
			owner, ownerOK := readWatchLockStateFromFile(f)
			_ = f.Close()
			release()
			if errors.Is(err, errWatchLockHeld) {
				return nil, watchLockContentionError(key, owner, ownerOK)
			}
			return nil, fmt.Errorf("%s: acquiring watch lock %s: %w", key, path, err)
		}
		writeWatchLockState(f, watchLockState{
			PID:       os.Getpid(),
			ID:        key.String(),
			DryRun:    dryRun,
			StartedAt: time.Now(),
		})
		held = append(held, heldLock{key: key, path: path, file: f})
	}

	return release, nil
}

// watchLockPath is the per-account ownership path. It lives under the config
// dir's watch namespace, never beside the credential store.
func watchLockPath(configDir string, key config.AccountKey) string {
	return filepath.Join(key.StatePath(filepath.Join(configDir, "watch")), watchLockName)
}

// watchLockProbe is the result of a nonblocking lock probe. held reports only
// whether some process currently owns the lock; owner is diagnostic metadata
// and is valid only when ownerOK is true.
type watchLockProbe struct {
	held    bool
	owner   watchLockState
	ownerOK bool
}

// probeWatchLock takes the account lock if it is free and releases it
// immediately. It never creates the lock file: a missing file means free. When
// another process holds the lock, the file's metadata is read for diagnostics.
func probeWatchLock(key config.AccountKey) (watchLockProbe, error) {
	dir, err := config.Dir()
	if err != nil {
		return watchLockProbe{}, err
	}
	f, err := os.OpenFile(watchLockPath(dir, key), os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return watchLockProbe{}, nil
	}
	if err != nil {
		return watchLockProbe{}, err
	}
	defer f.Close()

	if err := lockFile(f, true); err == nil {
		_ = unlockFile(f)
		return watchLockProbe{}, nil
	} else if errors.Is(err, errWatchLockHeld) {
		owner, ok := readWatchLockStateFromFile(f)
		return watchLockProbe{held: true, owner: owner, ownerOK: ok}, nil
	} else {
		return watchLockProbe{}, err
	}
}

// acquireBgLifecycleLock serializes managed background start/stop. It blocks
// until the lock is free, then holds it until the returned function is called.
func acquireBgLifecycleLock() (func(), error) {
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, bgLockName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := lockFile(f, false); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("acquiring %s: %w", path, err)
	}
	return func() {
		_ = unlockFile(f)
		_ = f.Close()
	}, nil
}

func distinctSortedKeys(keys []config.AccountKey) []config.AccountKey {
	seen := make(map[config.AccountKey]struct{}, len(keys))
	out := make([]config.AccountKey, 0, len(keys))
	for _, key := range keys {
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

func readWatchLockStateFromFile(f *os.File) (watchLockState, bool) {
	if _, err := f.Seek(0, 0); err != nil {
		return watchLockState{}, false
	}
	var st watchLockState
	if err := json.NewDecoder(f).Decode(&st); err != nil || st.PID <= 0 {
		return watchLockState{}, false
	}
	return st, true
}

// writeWatchLockState refreshes the diagnostic metadata. The lock is already
// held, so a failure here costs only the owner hint in a future contention
// error and is deliberately not fatal.
func writeWatchLockState(f *os.File, st watchLockState) {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	if err := f.Truncate(0); err != nil {
		return
	}
	if _, err := f.Seek(0, 0); err != nil {
		return
	}
	_, _ = f.Write(append(data, '\n'))
}

func watchLockContentionError(key config.AccountKey, owner watchLockState, ownerOK bool) error {
	text := localizedText()
	if !ownerOK {
		return fmt.Errorf(text.watchLockedUnknownFmt, key.String())
	}
	started := owner.StartedAt.Format("2006-01-02 15:04:05")
	return fmt.Errorf(text.watchAlreadyRunningFmt, key.String(), owner.PID, dryRunNote(owner.DryRun), started)
}
