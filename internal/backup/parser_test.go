package backup

import (
	"testing"
)

func TestParseResticSummary(t *testing.T) {
	rawOutput := `
{"message_type":"status","percent_done":0.5,"total_files":100,"files_done":50,"total_bytes":1000000,"bytes_done":500000}
{"message_type":"status","percent_done":1.0,"total_files":100,"files_done":100,"total_bytes":1000000,"bytes_done":1000000}
{"message_type":"summary","files_new":5,"files_changed":2,"files_unmodified":93,"dirs_new":1,"dirs_changed":0,"dirs_unmodified":10,"data_blobs":7,"tree_blobs":2,"data_added":2048576,"total_files_processed":100,"total_bytes_processed":1000000,"total_duration":4.32,"snapshot_id":"c1a2b3d4"}
`

	summary := ParseResticSummary(rawOutput)
	if summary == nil {
		t.Fatal("expected non-nil summary")
	}

	if summary.SnapshotID != "c1a2b3d4" {
		t.Errorf("expected snapshot_id 'c1a2b3d4', got %q", summary.SnapshotID)
	}
	if summary.FilesNew != 5 || summary.FilesChanged != 2 || summary.FilesUnmodified != 93 {
		t.Errorf("unexpected files counts: new=%d, changed=%d, unmodified=%d",
			summary.FilesNew, summary.FilesChanged, summary.FilesUnmodified)
	}
	if summary.DataAdded != 2048576 || summary.TotalBytes != 1000000 {
		t.Errorf("unexpected bytes: added=%d, total=%d", summary.DataAdded, summary.TotalBytes)
	}
	if summary.TotalDuration != 4.32 {
		t.Errorf("expected duration 4.32, got %f", summary.TotalDuration)
	}

	// Test with no summary line
	noSummary := `
some raw text output without json
{"message_type":"status","percent_done":0.1}
`
	if got := ParseResticSummary(noSummary); got != nil {
		t.Errorf("expected nil for output without summary, got %+v", got)
	}
}

func TestParseSnapshotsJSON(t *testing.T) {
	rawJSON := `[
		{
			"id": "1234567890abcdef",
			"time": "2026-08-20T12:00:00Z",
			"tree": "tree-hash",
			"paths": ["/var/www"],
			"hostname": "vps-01",
			"username": "root",
			"tags": ["prod"]
		}
	]`

	snapshots, err := ParseSnapshotsJSON(rawJSON)
	if err != nil {
		t.Fatalf("ParseSnapshotsJSON() error: %v", err)
	}
	if len(snapshots) != 1 {
		t.Fatalf("expected 1 snapshot, got %d", len(snapshots))
	}
	if snapshots[0].ID != "1234567890abcdef" {
		t.Errorf("expected id '1234567890abcdef', got %q", snapshots[0].ID)
	}
	if snapshots[0].ShortID != "12345678" {
		t.Errorf("expected short_id '12345678', got %q", snapshots[0].ShortID)
	}
	if snapshots[0].Hostname != "vps-01" {
		t.Errorf("expected hostname 'vps-01', got %q", snapshots[0].Hostname)
	}

	// Empty string
	empty, err := ParseSnapshotsJSON("")
	if err != nil || len(empty) != 0 {
		t.Errorf("expected empty slice for empty string, got %v (err: %v)", empty, err)
	}
}

func TestBuildSnapshotsScript_DeterministicEnv(t *testing.T) {
	job := Job{
		Name:    "test-job",
		Server:  "vps-01",
		Backend: "s3:bucket/path",
		Env: map[string]string{
			"ZZZ_KEY": "val3",
			"AAA_KEY": "val1",
			"MMM_KEY": "val2",
		},
	}

	first := BuildSnapshotsScript(job)
	for i := 0; i < 10; i++ {
		got := BuildSnapshotsScript(job)
		if got != first {
			t.Fatalf("BuildSnapshotsScript produced non-deterministic output at iteration %d:\nfirst:\n%s\ngot:\n%s", i, first, got)
		}
	}
}

func TestParseBytes(t *testing.T) {
	tests := []struct {
		input   string
		want    int64
		wantErr bool
	}{
		{"0 B", 0, false},
		{"0", 0, false},
		{"512 B", 512, false},
		{"1024 B", 1024, false},
		{"1 KiB", 1024, false},
		{"1.5 KiB", 1536, false},
		{"45.67 MiB", 47888466, false},
		{"1.5 GiB", 1610612736, false},
		{"2 TiB", 2199023255552, false},
		{"10 KB", 10000, false},
		{"1.2 MB", 1200000, false},
		{"1,024.5 KiB", 1049088, false},
		{"", 0, true},
		{"invalid", 0, true},
		{"10 unknownunit", 0, true},
		{"-5 MB", 0, true},
	}

	for _, tt := range tests {
		got, err := ParseBytes(tt.input)
		if (err != nil) != tt.wantErr {
			t.Errorf("ParseBytes(%q) error = %v, wantErr = %v", tt.input, err, tt.wantErr)
			continue
		}
		if !tt.wantErr && got != tt.want {
			t.Errorf("ParseBytes(%q) = %d, want %d", tt.input, got, tt.want)
		}
	}
}

func TestParseRestoreSummary(t *testing.T) {
	tests := []struct {
		name      string
		output    string
		wantFiles int64
		wantBytes int64
		wantNil   bool
	}{
		{
			name: "standard restic summary",
			output: `restic restore --verbose snap-123
restoring /var/www/index.html
Summary: Restored 142 files/dirs (45.67 MiB) in 0:02
Restore completed successfully.`,
			wantFiles: 142,
			wantBytes: 47888466,
		},
		{
			name: "short restic summary lowercase without prefix",
			output: `restoring files...
restored 25 files (10.000 MiB) in 0:01
done`,
			wantFiles: 25,
			wantBytes: 10485760,
		},
		{
			name:      "summary with comma formatted numbers",
			output:    `Summary: Restored 1,024 files/dirs (1.50 GiB) in 0:05`,
			wantFiles: 1024,
			wantBytes: 1610612736,
		},
		{
			name:      "zero restored",
			output:    `Summary: Restored 0 files/dirs (0 B) in 0:00`,
			wantFiles: 0,
			wantBytes: 0,
		},
		{
			name: "no summary in output",
			output: `starting restore...
permission denied
restore failed`,
			wantNil: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParseRestoreSummary(tt.output)
			if tt.wantNil {
				if got != nil {
					t.Fatalf("expected nil summary, got %+v", got)
				}
				return
			}
			if got == nil {
				t.Fatalf("expected non-nil summary")
			}
			if got.FilesRestored != tt.wantFiles {
				t.Errorf("FilesRestored = %d, want %d", got.FilesRestored, tt.wantFiles)
			}
			if got.TotalBytesRestored != tt.wantBytes {
				t.Errorf("TotalBytesRestored = %d, want %d", got.TotalBytesRestored, tt.wantBytes)
			}
		})
	}
}
