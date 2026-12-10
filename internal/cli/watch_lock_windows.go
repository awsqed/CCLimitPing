//go:build windows

package cli

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

const (
	lockfileExclusiveLock   = 0x00000002
	lockfileFailImmediately = 0x00000001
	// The lock sits in a dedicated high byte range so the metadata JSON at
	// offset 0 stays readable by contenders and by `bg status`.
	lockfileRangeOffsetHigh = uint32(1 << 30)
	lockfileRangeBytes      = 1
)

func watchLockOverlapped() windows.Overlapped {
	return windows.Overlapped{OffsetHigh: lockfileRangeOffsetHigh}
}

// lockFile takes an exclusive byte-range lock. When nonblocking is true and
// another process holds the lock, it returns errWatchLockHeld instead of
// waiting.
func lockFile(f *os.File, nonblocking bool) error {
	flags := uint32(lockfileExclusiveLock)
	if nonblocking {
		flags |= lockfileFailImmediately
	}
	overlapped := watchLockOverlapped()
	err := windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, lockfileRangeBytes, 0, &overlapped)
	if err == nil {
		return nil
	}
	if nonblocking && errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return errWatchLockHeld
	}
	return err
}

func unlockFile(f *os.File) error {
	overlapped := watchLockOverlapped()
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, lockfileRangeBytes, 0, &overlapped)
}
