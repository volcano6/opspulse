// Package filelock provides cross-process exclusive file locking.
package filelock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrAlreadyLocked is returned by TryLock when the file lock is held by another process.
var ErrAlreadyLocked = errors.New("file is already locked by another process")

// UnlockFunc releases the acquired file lock and cleans up associated resources.
type UnlockFunc func()

func resolveLockPath(targetPath string) string {
	if strings.HasSuffix(targetPath, ".lock") {
		return targetPath
	}
	return targetPath + ".lock"
}

// Lock acquires an exclusive, cross-process lock for the given target path.
// It uses a dedicated lock file (<path>.lock) to avoid interfering with
// atomic rename operations on the target file itself.
// The returned UnlockFunc must be called when the critical section is complete.
func Lock(targetPath string) (UnlockFunc, error) {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("failed to create lock file directory: %w", err)
	}

	lockPath := resolveLockPath(targetPath)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("failed to open lock file %q: %w", lockPath, err)
	}

	if err := lockFile(f); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("failed to acquire lock on %q: %w", lockPath, err)
	}

	return func() {
		_ = unlockFile(f)
		_ = f.Close()
	}, nil
}

// TryLock attempts to acquire an exclusive, cross-process lock for the given target path without blocking.
// If the lock is already held by another process, it immediately returns ErrAlreadyLocked.
func TryLock(targetPath string) (UnlockFunc, error) {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("failed to create lock file directory: %w", err)
	}

	lockPath := resolveLockPath(targetPath)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("failed to open lock file %q: %w", lockPath, err)
	}

	if err := tryLockFile(f); err != nil {
		_ = f.Close()
		if errors.Is(err, ErrAlreadyLocked) {
			return nil, ErrAlreadyLocked
		}
		return nil, fmt.Errorf("failed to acquire lock on %q: %w", lockPath, err)
	}

	return func() {
		_ = unlockFile(f)
		_ = f.Close()
	}, nil
}

