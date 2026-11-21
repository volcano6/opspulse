//go:build !windows

package server

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"strings"
)

// getMachineKey derives an AES-256 key from host-specific identifiers.
func getMachineKey() []byte {
	idBytes, err := os.ReadFile("/etc/machine-id")
	if err != nil || len(strings.TrimSpace(string(idBytes))) == 0 {
		idBytes, err = os.ReadFile("/var/lib/dbus/machine-id")
	}
	raw := strings.TrimSpace(string(idBytes))
	if raw == "" {
		host, _ := os.Hostname()
		raw = host + ":" + os.Getenv("USER")
	}
	hash := sha256.Sum256([]byte("opspulse-dpapi-salt:" + raw))
	return hash[:]
}

func encryptBytes(plaintext []byte) ([]byte, error) {
	if len(plaintext) == 0 {
		return nil, nil
	}
	key := getMachineKey()
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	ciphertext := gcm.Seal(nonce, nonce, plaintext, nil)
	return ciphertext, nil
}

func decryptBytes(ciphertext []byte) ([]byte, error) {
	if len(ciphertext) == 0 {
		return nil, nil
	}
	key := getMachineKey()
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonceSize := gcm.NonceSize()
	if len(ciphertext) < nonceSize {
		return nil, fmt.Errorf("ciphertext too short")
	}
	nonce, ct := ciphertext[:nonceSize], ciphertext[nonceSize:]
	plaintext, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt: %w", err)
	}
	return plaintext, nil
}
