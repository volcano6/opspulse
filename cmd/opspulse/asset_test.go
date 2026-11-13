package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/volcano6/opspulse/internal/asset"
	"github.com/volcano6/opspulse/internal/backup"
)

// Removing an asset that backup jobs still list requires --yes in non-interactive mode.
func TestAssetRemoveWarnsAboutReferencingBackupJobs(t *testing.T) {
	root := t.TempDir()
	setTestHome(t, root)

	if err := asset.NewDefaultStore().Save(asset.Asset{ID: "blogdb", Type: asset.TypeDatabase, Source: "/srv/mysql", Engine: "mysql"}); err != nil {
		t.Fatal(err)
	}
	if err := backup.NewDefaultStore().Save(backup.Job{Name: "webnightly", Server: "web", Assets: []string{"blogdb"}, Backend: "local:/srv/restic"}); err != nil {
		t.Fatal(err)
	}

	// 1. Without --yes in non-interactive mode, removal must be refused
	assetRemoveYes = false
	err := assetRemoveCmd.RunE(assetRemoveCmd, []string{"blogdb"})
	if err == nil {
		t.Fatal("expected refusal when removing referenced asset without --yes in non-interactive mode")
	}
	if !strings.Contains(err.Error(), "refusing to remove asset") || !strings.Contains(err.Error(), "--yes") {
		t.Errorf("error = %q, want refusal message directing to --yes", err)
	}

	// 2. With --yes, removal proceeds while warning on stderr
	assetRemoveYes = true
	defer func() { assetRemoveYes = false }()

	out := captureStderr(t, func() {
		if err := assetRemoveCmd.RunE(assetRemoveCmd, []string{"blogdb"}); err != nil {
			t.Errorf("referenced asset removal failed with --yes: %v", err)
		}
	})
	if !strings.Contains(out, "webnightly") {
		t.Errorf("stderr %q does not name the referencing backup job", out)
	}
	if _, err := asset.NewDefaultStore().Get("blogdb"); err == nil {
		t.Error("asset entry should be gone")
	}
}

// A config that cannot be parsed is reported, never treated as "no references".
func TestAssetRemoveReportsUnreadableBackupConfig(t *testing.T) {
	root := t.TempDir()
	setTestHome(t, root)

	if err := asset.NewDefaultStore().Save(asset.Asset{ID: "blogdb", Type: asset.TypeVolume, Source: "blogdata"}); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, backup.NewDefaultStore().FilePath())

	out := captureStderr(t, func() {
		if err := assetRemoveCmd.RunE(assetRemoveCmd, []string{"blogdb"}); err != nil {
			t.Errorf("unreadable backup config must not block asset removal: %v", err)
		}
	})
	if !strings.Contains(out, "could not read") {
		t.Errorf("stderr %q does not report the skipped reference check", out)
	}
	if _, err := asset.NewDefaultStore().Get("blogdb"); err == nil {
		t.Error("asset entry should be gone")
	}
}

func TestConfirmAssetRemoval(t *testing.T) {
	jobs := []string{"webnightly"}

	// 1. Referenced asset in non-interactive mode without --yes is refused
	err := confirmAssetRemoval(nil, io.Discard, "blogdb", jobs, false, false)
	if err == nil {
		t.Fatal("expected refusal in non-interactive mode without --yes")
	}
	if !strings.Contains(err.Error(), "re-run with --yes") {
		t.Errorf("error = %q, want --yes advice", err)
	}

	// 2. Referenced asset with --yes is accepted immediately
	if err := confirmAssetRemoval(nil, io.Discard, "blogdb", jobs, true, false); err != nil {
		t.Errorf("expected --yes to bypass confirmation, got: %v", err)
	}

	// 3. Referenced asset in interactive mode, declined by user
	var declinedBuf bytes.Buffer
	err = confirmAssetRemoval(strings.NewReader("n\n"), &declinedBuf, "blogdb", jobs, false, true)
	if err == nil {
		t.Fatal("declining confirmation should return error")
	}
	if !strings.Contains(declinedBuf.String(), "webnightly") {
		t.Errorf("prompt = %q, want referencing job name", declinedBuf.String())
	}

	// 4. Referenced asset in interactive mode, accepted by user
	err = confirmAssetRemoval(strings.NewReader("y\n"), io.Discard, "blogdb", jobs, false, true)
	if err != nil {
		t.Errorf("accepting confirmation should proceed, got: %v", err)
	}

	// 5. Unreferenced asset in interactive mode, declined
	err = confirmAssetRemoval(strings.NewReader("n\n"), io.Discard, "standalone", nil, false, true)
	if err == nil {
		t.Fatal("declining unreferenced confirmation should cancel")
	}

	// 6. Unreferenced asset in interactive mode, accepted
	err = confirmAssetRemoval(strings.NewReader("y\n"), io.Discard, "standalone", nil, false, true)
	if err != nil {
		t.Errorf("accepting unreferenced confirmation should proceed, got: %v", err)
	}

	// 7. Unreferenced asset in non-interactive mode without --yes is permitted directly
	if err := confirmAssetRemoval(nil, io.Discard, "standalone", nil, false, false); err != nil {
		t.Errorf("unreferenced asset in non-interactive mode should not be blocked: %v", err)
	}
}

