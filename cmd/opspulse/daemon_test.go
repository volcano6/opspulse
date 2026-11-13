package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/volcano6/opspulse/internal/config"
	"github.com/volcano6/opspulse/internal/filelock"
)

func TestDaemonExclusiveFileLock(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	lockPath := filepath.Join(config.Dir(), "daemon.lock")

	// 1. Acquire lock externally to simulate another running daemon instance
	unlock, err := filelock.TryLock(lockPath)
	if err != nil {
		t.Fatalf("failed to acquire mock daemon lock: %v", err)
	}

	// 2. Invoking ops daemon must fail immediately due to lock contention
	rootCmd.SetArgs([]string{"daemon", "--once"})
	runErr := rootCmd.Execute()
	if runErr == nil {
		unlock()
		t.Fatal("expected daemon execution to fail when lock is held, got nil")
	}

	if !strings.Contains(runErr.Error(), "another OpsPulse daemon instance is already running") {
		unlock()
		t.Fatalf("error = %q, want it to report another daemon instance is already running", runErr.Error())
	}

	// 3. Release external lock; subsequent TryLock should succeed
	unlock()

	unlockAfter, err := filelock.TryLock(lockPath)
	if err != nil {
		t.Fatalf("TryLock failed after previous instance released lock: %v", err)
	}
	unlockAfter()
}
