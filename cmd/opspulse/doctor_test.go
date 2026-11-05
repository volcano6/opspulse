package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/volcano6/opspulse/internal/doctor"
)

func TestRenderDoctorTable(t *testing.T) {
	results := []doctor.ServerHealth{
		{
			Name:            "vps-healthy",
			Host:            "1.2.3.4",
			Port:            22,
			Latency:         30 * time.Millisecond,
			DiskTotalGB:     50,
			DiskUsedGB:      15,
			DiskUsagePct:    30,
			DiskStatus:      doctor.StatusHealthy,
			DockerInstalled: true,
			DockerRunning:   true,
			ContainersRun:   3,
			ContainersStop:  0,
			DockerStatus:    doctor.StatusHealthy,
			OverallStatus:   doctor.StatusHealthy,
		},
		{
			Name:            "vps-warn",
			Host:            "5.6.7.8",
			Port:            2222,
			Latency:         120 * time.Millisecond,
			DiskTotalGB:     20,
			DiskUsedGB:      18,
			DiskUsagePct:    90,
			DiskStatus:      doctor.StatusCritical,
			DockerInstalled: true,
			DockerRunning:   false,
			DockerStatus:    doctor.StatusWarning,
			OverallStatus:   doctor.StatusCritical,
		},
		{
			Name:          "vps-offline",
			Host:          "9.9.9.9",
			Port:          22,
			OverallStatus: doctor.StatusUnreachable,
		},
		{
			Name:          "vps-unknown-key",
			Host:          "192.0.2.50",
			Port:          22,
			OverallStatus: doctor.StatusUnknownHostKey,
		},
		{
			Name:          "vps-mismatch-key",
			Host:          "192.0.2.51",
			Port:          22,
			OverallStatus: doctor.StatusHostKeyMismatch,
		},
	}

	var buf bytes.Buffer
	err := renderDoctorTable(&buf, results)
	if err != nil {
		t.Fatalf("renderDoctorTable error: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "SERVER") || !strings.Contains(out, "vps-healthy") || !strings.Contains(out, "vps-warn") || !strings.Contains(out, "vps-offline") || !strings.Contains(out, "vps-unknown-key") || !strings.Contains(out, "vps-mismatch-key") {
		t.Errorf("expected table to contain all server names:\n%s", out)
	}
	if !strings.Contains(out, "5.6.7.8:2222") {
		t.Errorf("expected non-standard port 2222 in output:\n%s", out)
	}
	if !strings.Contains(out, "HEALTHY") || !strings.Contains(out, "CRITICAL") || !strings.Contains(out, "UNREACHABLE") || !strings.Contains(out, "UNKNOWN_HOST_KEY") || !strings.Contains(out, "HOST_KEY_MISMATCH") {
		t.Errorf("expected all status labels in output:\n%s", out)
	}
}

func TestDoctorCmdFlags(t *testing.T) {
	cmd := doctorCmd
	if cmd.Flags().Lookup("filter") == nil {
		t.Error("expected --filter flag")
	}
	if cmd.Flags().Lookup("parallel") == nil {
		t.Error("expected --parallel flag")
	}
	if cmd.Flags().Lookup("timeout") == nil {
		t.Error("expected --timeout flag")
	}
	if cmd.Flags().Lookup("include-skipped") == nil {
		t.Error("expected --include-skipped flag")
	}
}

func TestPrintDoctorSummary_WithUnknownAndMismatchedKeys(t *testing.T) {
	results := []doctor.ServerHealth{
		{
			Name:          "vps-healthy",
			OverallStatus: doctor.StatusHealthy,
		},
		{
			Name:          "vps-new",
			OverallStatus: doctor.StatusUnknownHostKey,
		},
		{
			Name:          "vps-reinstalled",
			OverallStatus: doctor.StatusHostKeyMismatch,
		},
	}

	var buf bytes.Buffer
	err := printDoctorSummary(&buf, results, 1250*time.Millisecond)
	if err == nil {
		t.Fatal("expected doctor summary to return error when unknown/mismatched keys exist")
	}
	if !strings.Contains(err.Error(), "unverified server(s)") {
		t.Errorf("expected error to mention unverified servers, got: %v", err)
	}

	out := buf.String()
	for _, want := range []string{
		"1 Unknown Host Key",
		"1 Host Key Mismatch",
		"ops test vps-new",
		"ssh-keygen -R <host>",
		"OPSPULSE_TRUST_NEW_HOST_KEY=1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("summary output missing expected text %q:\n%s", want, out)
		}
	}
}

func TestPrintDoctorSummary_AllHealthy(t *testing.T) {
	results := []doctor.ServerHealth{
		{
			Name:          "vps-1",
			OverallStatus: doctor.StatusHealthy,
		},
		{
			Name:          "vps-2",
			OverallStatus: doctor.StatusHealthy,
		},
	}

	var buf bytes.Buffer
	err := printDoctorSummary(&buf, results, 500*time.Millisecond)
	if err != nil {
		t.Fatalf("expected nil error for all healthy servers, got: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "2 Healthy") {
		t.Errorf("expected '2 Healthy' in output:\n%s", out)
	}
}
