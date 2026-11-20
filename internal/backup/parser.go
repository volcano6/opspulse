package backup

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var (
	restoreSummaryRegex = regexp.MustCompile(`(?i)(?:summary:\s*)?restored\s+([0-9,]+)\s+(?:files\/dirs|files|items|dirs|entries)\s*\(([^)]+)\)`)
	byteSizeRegex       = regexp.MustCompile(`^([0-9,]+(?:\.[0-9]+)?)\s*([a-zA-Z]*)$`)
)

// ResticSummary captures the structured summary metrics from restic backup --json output.
type ResticSummary struct {
	MessageType     string  `json:"message_type"`
	FilesNew        int64   `json:"files_new"`
	FilesChanged    int64   `json:"files_changed"`
	FilesUnmodified int64   `json:"files_unmodified"`
	DirsNew         int64   `json:"dirs_new"`
	DirsChanged     int64   `json:"dirs_changed"`
	DirsUnmodified  int64   `json:"dirs_unmodified"`
	DataBlobs       int64   `json:"data_blobs"`
	TreeBlobs       int64   `json:"tree_blobs"`
	DataAdded       int64   `json:"data_added"`
	TotalFiles      int64   `json:"total_files_processed"`
	TotalBytes      int64   `json:"total_bytes_processed"`
	TotalDuration   float64 `json:"total_duration"`
	SnapshotID      string  `json:"snapshot_id"`
}

// ParseResticSummary scans the lines of restic output to find and parse the JSON summary event.
func ParseResticSummary(output string) *ResticSummary {
	scanner := bufio.NewScanner(strings.NewReader(output))
	const maxLineLength = 1024 * 1024 // 1MB buffer for large restic status lines
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, maxLineLength)

	var latestSummary *ResticSummary

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "{") || !strings.HasSuffix(line, "}") {
			continue
		}

		var summary ResticSummary
		if err := json.Unmarshal([]byte(line), &summary); err == nil && summary.MessageType == "summary" {
			latestSummary = &summary
		}
	}

	return latestSummary
}

// RestoreSummary captures metrics parsed from restic restore output.
type RestoreSummary struct {
	FilesRestored      int64
	TotalBytesRestored int64
}

// ParseBytes parses human-readable byte sizes (e.g., "142 B", "45.67 MiB", "1.5 GiB", "10 MB") into bytes.
func ParseBytes(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty byte size string")
	}

	matches := byteSizeRegex.FindStringSubmatch(s)
	if len(matches) != 3 {
		return 0, fmt.Errorf("invalid byte size format: %q", s)
	}

	valStr := strings.ReplaceAll(matches[1], ",", "")
	val, err := strconv.ParseFloat(valStr, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid number %q in byte size: %w", matches[1], err)
	}
	if val < 0 {
		return 0, fmt.Errorf("negative byte size %q not allowed", s)
	}

	unit := strings.ToUpper(strings.TrimSpace(matches[2]))
	var multiplier float64

	switch unit {
	case "", "B":
		multiplier = 1
	// Binary units (IEC)
	case "KIB", "K":
		multiplier = 1024
	case "MIB", "M":
		multiplier = 1024 * 1024
	case "GIB", "G":
		multiplier = 1024 * 1024 * 1024
	case "TIB", "T":
		multiplier = 1024 * 1024 * 1024 * 1024
	case "PIB", "P":
		multiplier = 1024 * 1024 * 1024 * 1024 * 1024
	case "EIB", "E":
		multiplier = 1024 * 1024 * 1024 * 1024 * 1024 * 1024
	// Decimal units (SI)
	case "KB":
		multiplier = 1000
	case "MB":
		multiplier = 1000 * 1000
	case "GB":
		multiplier = 1000 * 1000 * 1000
	case "TB":
		multiplier = 1000 * 1000 * 1000 * 1000
	case "PB":
		multiplier = 1000 * 1000 * 1000 * 1000 * 1000
	case "EB":
		multiplier = 1000 * 1000 * 1000 * 1000 * 1000 * 1000
	default:
		return 0, fmt.Errorf("unknown byte unit %q", unit)
	}

	bytesVal := int64(math.Round(val * multiplier))
	return bytesVal, nil
}

// ParseRestoreSummary scans lines of restic restore output for the summary line
// and returns parsed RestoreSummary metrics, or nil if no summary is found.
func ParseRestoreSummary(output string) *RestoreSummary {
	scanner := bufio.NewScanner(strings.NewReader(output))
	const maxLineLength = 1024 * 1024
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, maxLineLength)

	var latestSummary *RestoreSummary

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		matches := restoreSummaryRegex.FindStringSubmatch(line)
		if len(matches) == 3 {
			filesStr := strings.ReplaceAll(matches[1], ",", "")
			files, err := strconv.ParseInt(filesStr, 10, 64)
			if err != nil {
				continue
			}

			bytesVal, err := ParseBytes(matches[2])
			if err != nil {
				continue
			}

			latestSummary = &RestoreSummary{
				FilesRestored:      files,
				TotalBytesRestored: bytesVal,
			}
		}
	}

	return latestSummary
}
