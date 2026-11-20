package logger

import (
	"bytes"
	"fmt"
	"sync"
	"testing"
)

func TestRedact_PrivateKey(t *testing.T) {
	ClearSecrets()
	defer ClearSecrets()

	tests := []struct {
		name     string
		input    string
		contains string
		excluded string
	}{
		{
			name: "OpenSSH private key block",
			input: `Error occurred:
-----BEGIN OPENSSH PRIVATE KEY-----
b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAABlwAAAAdzc2gtcn
NhAAAAAwEAAQAAAYEAu+5h1234567890abcdefghijklmnopqrstuvwxyz
-----END OPENSSH PRIVATE KEY-----
Connection refused.`,
			contains: "[REDACTED PRIVATE KEY]",
			excluded: "b3BlbnNzaC1rZXktdjE",
		},
		{
			name: "RSA private key block",
			input: `Certificate error:
-----BEGIN RSA PRIVATE KEY-----
MIIEowIBAAKCAQEA0+abc123xyz456
-----END RSA PRIVATE KEY-----
`,
			contains: "[REDACTED PRIVATE KEY]",
			excluded: "MIIEowIBAAKCAQEA0",
		},
		{
			name: "Generic private key block",
			input: `-----BEGIN PRIVATE KEY-----
MC4CAQAwBQYDK2VwBCIEIP...
-----END PRIVATE KEY-----`,
			contains: "[REDACTED PRIVATE KEY]",
			excluded: "MC4CAQAwBQYDK2Vw",
		},
		{
			name: "Unclosed private key header",
			input: `Found key:
-----BEGIN OPENSSH PRIVATE KEY-----
aborted unexpectedly`,
			contains: "[REDACTED PRIVATE KEY]",
			excluded: "-----BEGIN OPENSSH PRIVATE KEY-----",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			w := NewRedactingWriter(&buf)

			n, err := w.Write([]byte(tc.input))
			if err != nil {
				t.Fatalf("unexpected write error: %v", err)
			}
			if n != len(tc.input) {
				t.Fatalf("expected write length %d, got %d", len(tc.input), n)
			}

			output := buf.String()
			if bytes.Contains([]byte(output), []byte(tc.excluded)) {
				t.Errorf("output still contains sensitive data %q: %s", tc.excluded, output)
			}
			if !bytes.Contains([]byte(output), []byte(tc.contains)) {
				t.Errorf("output missing expected redacted placeholder %q: %s", tc.contains, output)
			}
		})
	}
}

func TestRedact_RegisteredSecrets(t *testing.T) {
	ClearSecrets()
	defer ClearSecrets()

	secret1 := "SuperSecretPassword123!"
	secret2 := "ghp_VerySecretGitHubToken999"

	RegisterSecret(secret1)
	RegisterSecret(secret2)

	input := fmt.Sprintf("failed to connect with password %s and token %s on host", secret1, secret2)
	var buf bytes.Buffer
	w := NewRedactingWriter(&buf)

	n, err := w.Write([]byte(input))
	if err != nil {
		t.Fatalf("unexpected write error: %v", err)
	}
	if n != len(input) {
		t.Fatalf("expected written %d, got %d", len(input), n)
	}

	out := buf.String()
	if bytes.Contains([]byte(out), []byte(secret1)) {
		t.Errorf("output still contains secret1: %s", out)
	}
	if bytes.Contains([]byte(out), []byte(secret2)) {
		t.Errorf("output still contains secret2: %s", out)
	}
	expected := "failed to connect with password [REDACTED] and token [REDACTED] on host"
	if out != expected {
		t.Errorf("expected %q, got %q", expected, out)
	}
}

func TestRedact_ShortOrEmptySecretIgnored(t *testing.T) {
	ClearSecrets()
	defer ClearSecrets()

	// Short or whitespace secrets should be ignored
	RegisterSecret("")
	RegisterSecret("   ")
	RegisterSecret("a")
	RegisterSecret("abc")

	input := "abc is a normal word and should not be redacted"
	var buf bytes.Buffer
	w := NewRedactingWriter(&buf)

	_, err := w.Write([]byte(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if buf.String() != input {
		t.Errorf("expected %q, got %q", input, buf.String())
	}
}

func TestRedact_SubstringsOrdered(t *testing.T) {
	ClearSecrets()
	defer ClearSecrets()

	// Shorter secret is a substring of longer secret
	short := "pass"
	longer := "password123"

	RegisterSecret(short)
	RegisterSecret(longer)

	input := "the secret is password123 indeed"
	var buf bytes.Buffer
	w := NewRedactingWriter(&buf)

	_, err := w.Write([]byte(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	expected := "the secret is [REDACTED] indeed"
	if buf.String() != expected {
		t.Errorf("expected %q, got %q", expected, buf.String())
	}
}

func TestRedact_UnregisterAndClear(t *testing.T) {
	ClearSecrets()
	defer ClearSecrets()

	secret := "TemporarySecretToken"
	RegisterSecret(secret)

	var buf bytes.Buffer
	w := NewRedactingWriter(&buf)
	_, _ = w.Write([]byte("token is " + secret))
	if buf.String() != "token is [REDACTED]" {
		t.Fatalf("expected redacted, got %s", buf.String())
	}

	buf.Reset()
	UnregisterSecret(secret)
	_, _ = w.Write([]byte("token is " + secret))
	if buf.String() != "token is "+secret {
		t.Fatalf("expected unredacted after UnregisterSecret, got %s", buf.String())
	}
}

func TestRedact_Concurrency(t *testing.T) {
	ClearSecrets()
	defer ClearSecrets()

	var buf bytes.Buffer
	w := NewRedactingWriter(&buf)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			secret := fmt.Sprintf("SecretThread%04d", idx)
			RegisterSecret(secret)
			msg := fmt.Sprintf("thread message with %s and some common text\n", secret)
			_, _ = w.Write([]byte(msg))
		}(i)
	}
	wg.Wait()
}
