// Package logger provides structured logging and output redaction for OpsPulse.
package logger

import (
	"bytes"
	"io"
	"regexp"
	"sort"
	"strings"
	"sync"
)

var (
	secretsMu         sync.RWMutex
	registeredSecrets = make(map[string]struct{})

	// privateKeyBlockRegex matches multi-line PEM private key blocks.
	privateKeyBlockRegex = regexp.MustCompile(`(?s)-----BEGIN (?:[A-Z0-9_-]+ )?PRIVATE KEY(?: BLOCK)?-----[\s\S]*?-----END (?:[A-Z0-9_-]+ )?PRIVATE KEY(?: BLOCK)?-----`)

	// privateKeyLineRegex matches individual PEM private key header/footer markers.
	privateKeyLineRegex = regexp.MustCompile(`-----BEGIN (?:[A-Z0-9_-]+ )?PRIVATE KEY(?: BLOCK)?-----|-----END (?:[A-Z0-9_-]+ )?PRIVATE KEY(?: BLOCK)?-----`)
)

// RegisterSecret registers a sensitive string that should be redacted from output.
// Secrets shorter than 4 characters or consisting solely of whitespace are ignored
// to prevent accidental redaction of common short words or syntax tokens.
func RegisterSecret(secret string) {
	trimmed := strings.TrimSpace(secret)
	if len(trimmed) < 4 {
		return
	}
	secretsMu.Lock()
	defer secretsMu.Unlock()
	registeredSecrets[trimmed] = struct{}{}
}

// UnregisterSecret removes a previously registered secret.
func UnregisterSecret(secret string) {
	trimmed := strings.TrimSpace(secret)
	secretsMu.Lock()
	defer secretsMu.Unlock()
	delete(registeredSecrets, trimmed)
}

// ClearSecrets removes all registered secrets. Intended primarily for testing.
func ClearSecrets() {
	secretsMu.Lock()
	defer secretsMu.Unlock()
	registeredSecrets = make(map[string]struct{})
}

// Redact sanitizes a string by replacing private key blocks and registered secrets
// with redact placeholders.
func Redact(s string) string {
	if s == "" {
		return s
	}

	// 1. Redact full private key blocks first.
	result := privateKeyBlockRegex.ReplaceAllString(s, "[REDACTED PRIVATE KEY]")

	// 2. Redact standalone header/footer lines if any remain unclosed.
	result = privateKeyLineRegex.ReplaceAllString(result, "[REDACTED PRIVATE KEY]")

	// 3. Redact registered secrets (sorted descending by length to avoid partial prefix clobbering).
	secretsMu.RLock()
	if len(registeredSecrets) == 0 {
		secretsMu.RUnlock()
		return result
	}

	list := make([]string, 0, len(registeredSecrets))
	for secret := range registeredSecrets {
		list = append(list, secret)
	}
	secretsMu.RUnlock()

	sort.Slice(list, func(i, j int) bool {
		return len(list[i]) > len(list[j])
	})

	for _, secret := range list {
		result = strings.ReplaceAll(result, secret, "[REDACTED]")
	}

	return result
}

// RedactingWriter wraps an io.Writer and intercepts writes to sanitize any sensitive
// data before it reaches the underlying output stream.
type RedactingWriter struct {
	out io.Writer
	mu  sync.Mutex
}

// NewRedactingWriter creates a new RedactingWriter wrapping out.
func NewRedactingWriter(out io.Writer) *RedactingWriter {
	if out == nil {
		out = io.Discard
	}
	return &RedactingWriter{out: out}
}

// Write intercepts the byte slice, sanitizes it, and writes the redacted result to the underlying writer.
// In accordance with the io.Writer contract, it returns len(p) on success so callers (such as io.Copy)
// do not perceive a short write if redaction changes the byte count.
func (w *RedactingWriter) Write(p []byte) (n int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if len(p) == 0 {
		return 0, nil
	}

	// Fast path: if no secrets registered and no PEM prefix, check for quick substring.
	hasPemPrefix := bytes.Contains(p, []byte("-----BEGIN")) || bytes.Contains(p, []byte("PRIVATE KEY"))

	secretsMu.RLock()
	hasSecrets := len(registeredSecrets) > 0
	secretsMu.RUnlock()

	if !hasPemPrefix && !hasSecrets {
		return w.out.Write(p)
	}

	redacted := Redact(string(p))
	_, err = w.out.Write([]byte(redacted))
	if err != nil {
		return 0, err
	}
	return len(p), nil
}
