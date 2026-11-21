package server

import (
	"strings"
	"testing"
)

func TestDPAPI_EncryptDecryptRoundTrip(t *testing.T) {
	cases := []string{
		"simple-password",
		"complex!@#$%^&*()_+~`",
		"包含中文密码123456",
		"spaces in password   ",
		"a",
	}

	for _, tc := range cases {
		enc, err := EncryptPassword(tc)
		if err != nil {
			t.Fatalf("EncryptPassword(%q) failed: %v", tc, err)
		}
		if !IsEncrypted(enc) {
			t.Fatalf("EncryptPassword(%q) did not produce 'enc:' prefix: %q", tc, enc)
		}
		if !strings.HasPrefix(enc, EncryptedPrefix) {
			t.Fatalf("expected prefix %q, got %q", EncryptedPrefix, enc)
		}

		dec, err := DecryptPassword(enc)
		if err != nil {
			t.Fatalf("DecryptPassword(%q) failed: %v", enc, err)
		}
		if dec != tc {
			t.Fatalf("round trip mismatch: got %q, want %q", dec, tc)
		}
	}
}

func TestDPAPI_EmptyPassword(t *testing.T) {
	enc, err := EncryptPassword("")
	if err != nil {
		t.Fatalf("EncryptPassword(\"\") failed: %v", err)
	}
	if enc != "" {
		t.Fatalf("expected empty string, got %q", enc)
	}

	dec, err := DecryptPassword("")
	if err != nil {
		t.Fatalf("DecryptPassword(\"\") failed: %v", err)
	}
	if dec != "" {
		t.Fatalf("expected empty string, got %q", dec)
	}
}

func TestDPAPI_IdempotentEncryption(t *testing.T) {
	plain := "my-secret-pw"
	enc1, err := EncryptPassword(plain)
	if err != nil {
		t.Fatalf("first encryption failed: %v", err)
	}
	enc2, err := EncryptPassword(enc1)
	if err != nil {
		t.Fatalf("second encryption failed: %v", err)
	}
	if enc1 != enc2 {
		t.Fatalf("expected idempotent encryption, got %q != %q", enc1, enc2)
	}
}

func TestDPAPI_PlaintextFallback(t *testing.T) {
	plain := "not-encrypted-password"
	dec, err := DecryptPassword(plain)
	if err != nil {
		t.Fatalf("DecryptPassword on plaintext failed: %v", err)
	}
	if dec != plain {
		t.Fatalf("expected %q, got %q", plain, dec)
	}
}

func TestDPAPI_CorruptedCiphertext(t *testing.T) {
	badBase64 := EncryptedPrefix + "not-valid-base64!@#"
	if _, err := DecryptPassword(badBase64); err == nil {
		t.Fatal("expected error on invalid base64, got nil")
	}

	corruptedData := EncryptedPrefix + "AQAA"
	if _, err := DecryptPassword(corruptedData); err == nil {
		t.Fatal("expected error on truncated ciphertext, got nil")
	}
}
